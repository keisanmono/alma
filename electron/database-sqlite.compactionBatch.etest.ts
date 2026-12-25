import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { performance } from 'node:perf_hooks';
import { DatabaseService, type ChatMessage } from './database-sqlite';
import type { ChatMessageMetadata } from './database-schema';

type VersionInfoRow = { id: string; slotId: string | null; createdAt: string };

function buildVersionIndexBySlot(versionInfo: VersionInfoRow[]): Map<string, VersionInfoRow[]> {
    const bySlot = new Map<string, VersionInfoRow[]>();
    for (const row of versionInfo) {
        const slot = row.slotId || row.id;
        let siblings = bySlot.get(slot);
        if (!siblings) {
            siblings = [];
            bySlot.set(slot, siblings);
        }
        siblings.push(row);
    }
    for (const siblings of bySlot.values()) {
        if (siblings.length > 1) {
            siblings.sort((a, b) => a.createdAt.localeCompare(b.createdAt));
        }
    }
    return bySlot;
}

function enrichVersionMetadata(
    message: ChatMessage,
    versionIndexBySlot: Map<string, VersionInfoRow[]> | null,
    getVersionInfo: (threadId: string) => VersionInfoRow[]
): { slotId: string; depth: number; versionIndex: number; versionCount: number } {
    const slot = message.slotId || message.id;
    const siblings = versionIndexBySlot
        ? (versionIndexBySlot.get(slot) ?? [])
        : getVersionInfo(message.threadId)
              .filter(m => (m.slotId || m.id) === slot)
              .sort((a, b) => a.createdAt.localeCompare(b.createdAt));
    const idx = siblings.findIndex(s => s.id === message.id);
    return {
        slotId: slot,
        depth: typeof message.depth === 'number' ? message.depth : 0,
        versionIndex: idx === -1 ? 0 : idx,
        versionCount: siblings.length,
    };
}

let db: DatabaseService;
let tmpDir: string;

beforeEach(async () => {
    tmpDir = fs.mkdtempSync(path.join(os.tmpdir(), 'alma-compaction-batch-etest-'));
    db = new DatabaseService();
    (db as unknown as { dbPath: string }).dbPath = path.join(tmpDir, 'test.db');
    await db.initialize();
});

afterEach(() => {
    db.close();
    fs.rmSync(tmpDir, { recursive: true, force: true });
});

describe('compaction batch queries in real SQLite', () => {
    it('getMessagesByIds handles empty arrays, preserves caller order, skips missing IDs, and chunks >500 IDs', () => {
        expect(db.getMessagesByIds([])).toEqual([]);

        const thread = db.createThread('batch-get-test');
        const createdIds: string[] = [];
        db.writeTransaction(() => {
            for (let i = 0; i < 620; i++) {
                const [msg] = db.addMessage(
                    thread.id,
                    { id: `m-${i}`, role: i % 2 === 0 ? 'user' : 'assistant', parts: [{ type: 'text', text: `msg ${i}` }] },
                    { appendToActivePath: true }
                );
                createdIds.push(msg.id);
            }
        });

        // Reverse order + missing IDs across >500 items (forces multiple inArray chunks)
        const requestedIds = [...createdIds.slice().reverse(), 'nonexistent-1', 'nonexistent-2'];
        const fetched = db.getMessagesByIds(requestedIds);

        expect(fetched).toHaveLength(620);
        expect(fetched.map(m => m.id)).toEqual(createdIds.slice().reverse());
    });

    it('updateMessagesMetadataBatch preserves existing keys, deep-merges usage, ignores missing IDs, and matches updateMessageMetadata', () => {
        expect(db.updateMessagesMetadataBatch([])).toEqual([]);

        const threadBatch = db.createThread('batch-update-test');
        const threadSingle = db.createThread('single-update-test');

        const initialMetadataA: ChatMessageMetadata = {
            turnEndReason: 'stop',
            snapshotId: 'snap-a',
            usage: { inputTokens: 120, outputTokens: 45, totalTokens: 165 },
        };
        const initialMetadataB: ChatMessageMetadata = {
            turnEndReason: 'length',
            usage: { inputTokens: 300, reasoningTokens: 80 },
        };

        const [batchA] = db.addMessage(
            threadBatch.id,
            { id: 'a', role: 'assistant', parts: [{ type: 'text', text: 'reply A' }] },
            { appendToActivePath: true, metadata: initialMetadataA }
        );
        const [batchB] = db.addMessage(
            threadBatch.id,
            { id: 'b', role: 'user', parts: [{ type: 'text', text: 'prompt B' }] },
            { appendToActivePath: true, metadata: initialMetadataB }
        );

        const [singleA] = db.addMessage(
            threadSingle.id,
            { id: 'a', role: 'assistant', parts: [{ type: 'text', text: 'reply A' }] },
            { appendToActivePath: true, metadata: initialMetadataA }
        );
        const [singleB] = db.addMessage(
            threadSingle.id,
            { id: 'b', role: 'user', parts: [{ type: 'text', text: 'prompt B' }] },
            { appendToActivePath: true, metadata: initialMetadataB }
        );

        const patchA: ChatMessageMetadata = {
            isCompacted: true,
            usage: { outputTokens: 50, cachedInputTokens: 20 },
        };
        const patchB: ChatMessageMetadata = {
            compactedPartsBefore: 3,
            usage: { outputTokens: 10 },
        };

        const batchUpdated = db.updateMessagesMetadataBatch([
            { id: batchA.id, metadata: patchA },
            { id: 'missing-id-should-be-ignored', metadata: { isCompacted: true } },
            { id: batchB.id, metadata: patchB },
        ]);

        const singleUpdatedA = db.updateMessageMetadata(singleA.id, patchA)!;
        const singleUpdatedB = db.updateMessageMetadata(singleB.id, patchB)!;

        expect(batchUpdated).toHaveLength(2);
        expect(batchUpdated[0].id).toBe(batchA.id);
        expect(batchUpdated[1].id).toBe(batchB.id);

        // Metadata and deep-merged usage must match updateMessageMetadata identically
        expect(batchUpdated[0].metadata).toEqual(singleUpdatedA.metadata);
        expect(batchUpdated[1].metadata).toEqual(singleUpdatedB.metadata);
        expect(batchUpdated[0].metadata).toEqual({
            turnEndReason: 'stop',
            snapshotId: 'snap-a',
            isCompacted: true,
            usage: { inputTokens: 120, outputTokens: 50, totalTokens: 165, cachedInputTokens: 20 },
        });
        expect(batchUpdated[1].metadata).toEqual({
            turnEndReason: 'length',
            compactedPartsBefore: 3,
            usage: { inputTokens: 300, reasoningTokens: 80, outputTokens: 10 },
        });

        // Verify persisted rows in SQLite match returned rows
        expect(db.getMessageById(batchA.id)?.metadata).toEqual(batchUpdated[0].metadata);
        expect(db.getMessageById(batchB.id)?.metadata).toEqual(batchUpdated[1].metadata);
    });

    it('benchmarks 500-message thread compacting 300 rows with O(1) version scans and chunked batch reads', () => {
        const TOTAL_MESSAGES = 500;
        const COMPACT_COUNT = 300;

        const seedThread = (title: string) => {
            const thread = db.createThread(title);
            const messageIds: string[] = [];
            db.writeTransaction(() => {
                for (let i = 0; i < TOTAL_MESSAGES; i++) {
                    const role = i % 2 === 0 ? 'user' : 'assistant';
                    // Add a few multi-version slots to verify versionIndex/versionCount parity
                    const sharedSlot = i >= 10 && i < 13 ? `${thread.id}--slot-shared` : null;
                    const [msg] = db.addMessage(
                        thread.id,
                        { id: `msg-${i}`, role, parts: [{ type: 'text', text: `Message ${i}` }] },
                        {
                            slotId: sharedSlot,
                            depth: i,
                            appendToActivePath: true,
                            metadata: { turnEndReason: 'stop', usage: { inputTokens: 100 + i } },
                        }
                    );
                    messageIds.push(msg.id);
                }
            });
            return { thread, messageIds };
        };

        const baselineSeed = seedThread('baseline-500');
        const batchedSeed = seedThread('batched-500');

        const baselineCompactIds = baselineSeed.messageIds.slice(0, COMPACT_COUNT);
        const batchedCompactIds = batchedSeed.messageIds.slice(0, COMPACT_COUNT);

        // --- Baseline (before): per-row updateMessageMetadata + getMessageById + per-row getMessageVersionInfoByThreadId ---
        const getByIdSpyBefore = vi.spyOn(db, 'getMessageById');
        const versionInfoSpyBefore = vi.spyOn(db, 'getMessageVersionInfoByThreadId');

        const baselineStart = performance.now();
        const baselineEnriched: Array<{ slotId: string; depth: number; versionIndex: number; versionCount: number }> = [];
        db.writeTransaction(() => {
            for (const id of baselineCompactIds) {
                db.updateMessageMetadata(id, { isCompacted: true });
            }
            for (const id of baselineCompactIds) {
                const updated = db.getMessageById(id);
                if (updated) {
                    baselineEnriched.push(enrichVersionMetadata(updated, null, tid => db.getMessageVersionInfoByThreadId(tid)));
                }
            }
            const [indicator] = db.addMessage(
                baselineSeed.thread.id,
                { id: 'compaction-baseline', role: 'assistant', parts: [{ type: 'text', text: 'Compacted 300 messages' }] },
                { appendToActivePath: true, metadata: { isCompactionIndicator: true, compactedMessageCount: COMPACT_COUNT } }
            );
            baselineEnriched.push(enrichVersionMetadata(indicator, null, tid => db.getMessageVersionInfoByThreadId(tid)));
        });
        const baselineMs = performance.now() - baselineStart;
        const baselineGetByIdCalls = getByIdSpyBefore.mock.calls.length;
        const baselineVersionInfoCalls = versionInfoSpyBefore.mock.calls.length;
        getByIdSpyBefore.mockRestore();
        versionInfoSpyBefore.mockRestore();

        // --- Batched (after): updateMessagesMetadataBatch inside writeTransaction, single version scan + enrichment after commit ---
        const getByIdSpyAfter = vi.spyOn(db, 'getMessageById');
        const getByIdsSpyAfter = vi.spyOn(db, 'getMessagesByIds');
        const versionInfoSpyAfter = vi.spyOn(db, 'getMessageVersionInfoByThreadId');

        const batchedStart = performance.now();
        const { updatedRows, indicatorDbMsg } = db.writeTransaction(() => {
            const updated = db.updateMessagesMetadataBatch(batchedCompactIds.map(id => ({ id, metadata: { isCompacted: true } })));
            const [indicator] = db.addMessage(
                batchedSeed.thread.id,
                { id: 'compaction-batched', role: 'assistant', parts: [{ type: 'text', text: 'Compacted 300 messages' }] },
                { appendToActivePath: true, metadata: { isCompactionIndicator: true, compactedMessageCount: COMPACT_COUNT } }
            );
            return { updatedRows: updated, indicatorDbMsg: indicator };
        });

        // Post-commit broadcast enrichment (outside SQLite write lock)
        const versionIndexBySlot = buildVersionIndexBySlot(db.getMessageVersionInfoByThreadId(batchedSeed.thread.id));
        const batchedEnriched: Array<{ slotId: string; depth: number; versionIndex: number; versionCount: number }> = [];
        for (const row of updatedRows) {
            batchedEnriched.push(enrichVersionMetadata(row, versionIndexBySlot, tid => db.getMessageVersionInfoByThreadId(tid)));
        }
        batchedEnriched.push(enrichVersionMetadata(indicatorDbMsg, versionIndexBySlot, tid => db.getMessageVersionInfoByThreadId(tid)));
        const batchedMs = performance.now() - batchedStart;

        const batchedGetByIdCalls = getByIdSpyAfter.mock.calls.length;
        const batchedGetByIdsCalls = getByIdsSpyAfter.mock.calls.length;
        const batchedVersionInfoCalls = versionInfoSpyAfter.mock.calls.length;
        getByIdSpyAfter.mockRestore();
        getByIdsSpyAfter.mockRestore();
        versionInfoSpyAfter.mockRestore();

        console.log(
            `[CompactionBatchBenchmark] 500-msg thread, 300 compacted rows | ` +
                `before: ${baselineMs.toFixed(2)}ms (getMessageById=${baselineGetByIdCalls}, getMessageVersionInfoByThreadId=${baselineVersionInfoCalls}) | ` +
                `after: ${batchedMs.toFixed(2)}ms (getMessageById=${batchedGetByIdCalls}, getMessagesByIds=${batchedGetByIdsCalls}, getMessageVersionInfoByThreadId=${batchedVersionInfoCalls})`
        );

        // Verify query count reduction: O(N x M) -> O(N + M)
        // Both paths incur the same post-update indexMessageTimeClues / addMessage getMessageById calls,
        // while the batched path eliminates all 2 * COMPACT_COUNT per-row compaction reads (update + reload).
        expect(baselineGetByIdCalls - batchedGetByIdCalls).toBe(COMPACT_COUNT * 2);
        expect(baselineVersionInfoCalls).toBe(COMPACT_COUNT + 1); // 300 compacted + 1 indicator
        expect(batchedGetByIdsCalls).toBe(1); // 1 chunked IN (...) read for 300 rows
        expect(batchedVersionInfoCalls).toBe(1); // O(1) version scan for all 301 broadcasts

        // Verify identical version metadata (normalize threadId prefix in slotId)
        expect(batchedEnriched).toHaveLength(COMPACT_COUNT + 1);
        for (let i = 0; i < COMPACT_COUNT; i++) {
            expect({
                ...batchedEnriched[i],
                slotId: batchedEnriched[i].slotId.replace(batchedSeed.thread.id, 'THREAD'),
            }).toEqual({
                ...baselineEnriched[i],
                slotId: baselineEnriched[i].slotId.replace(baselineSeed.thread.id, 'THREAD'),
            });
        }
        // Indicator row version info (present because versionIndexBySlot was built after commit)
        const indicatorMeta = batchedEnriched[COMPACT_COUNT];
        expect(indicatorMeta.versionIndex).toBe(0);
        expect(indicatorMeta.versionCount).toBe(1);
        expect(indicatorMeta.slotId).toBe(indicatorDbMsg.id);
    });
});
