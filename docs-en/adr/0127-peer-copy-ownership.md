# ADR 0127: A Peer Copy Is Held by the Process That Coordinates It; When the Coordinator Is Gone, the Server Holding the Target Node's Session Takes It Over, Keeps the Original Transfer, and Judges It Alive by the Receiver's Progress

Date: 2026-12-05 · Status: accepted (by the product owner on 2026-12-07; GWKS-778, GWKS-779), not yet implemented (implementation in patch set C)

## Background

The server coordinates peer image and model copies, and the agents on the source and target nodes send and receive the bytes directly. An image copy is coordinated by `runDirectImageSync` in the server process that started it, which records the transfers it coordinates in `imageSyncOwners`. A model copy is coordinated by `runModelSync` within one controller leadership term, which records them in `modelSyncRuns`. Only the coordinator writes a transfer's outcome.

The coordinator can disappear before the transfer ends:

- **Images (GWKS-778)**: when the server process is killed, its database helper is killed, or it stops for lack of a majority, no outcome is written. The row stays `syncing`. Reconnect reuse and the stall watch both relied on `updated_at`, treating an update within two minutes as a live transfer (`docs/how-to/peer-sync-models.md` said "the original transfer is reused if it has made progress within the last two minutes"). But the target node's image inventory refreshes the row's `updated_at` every minute (`node_image_presence.go`), so the row always looks fresh, and no path ever acts on it.
- **Models (GWKS-779)**: when a term ends, `cancelAllModelSyncs` cancels the transfers in flight, and `runModelSync` writes nothing, under the rule that an ended term does not write. A model that a deployment needs is asked for again on the next reconcile. An operator's sync belongs to no deployment: the row stays `syncing`, and a manual retry just returns that row.

Root cause classification: definition. Who owns a transfer in flight, and who owns it once its coordinator is gone, was not defined; the recovery paths used `updated_at` as a stand-in for liveness, and `updated_at` does not mean there is a coordinator.

One more fact shapes the takeover: agents handle RPCs on `context.Background()`, and the protocol has no message that cancels an RPC in flight (there are per-transfer stop RPCs, which the takeover itself uses). So after the coordinator disappears, the source node may still be sending and the target node's receiver may still be receiving (a receiver's registration expires after 10 minutes).

## Decision

1. **A transfer in flight is held by the process (for a model, the term) that coordinates it, and being held is being alive.** A `syncing` peer row is alive while a coordinator in this process holds its transfer id (`imageSyncOwners` for images, `modelSyncRuns` for models), and no recovery path touches it. A row that no coordinator holds has lost its coordinator. `updated_at` is no longer evidence of liveness; this replaces the rule "reuse the original transfer if it made progress within two minutes".

2. **The server holding the target node's session takes it over.** A transfer's RPCs all go through the target node's agent session, so the server holding that session takes it over (in a control-plane cluster, the leader; a member that does not lead has no agent sessions and never takes a row over). When:
   - Images: when the source or target node reconnects (`resumeDirectImageTransfers`), on each check of the row's stall watch, and on an operator's start or retry.
   - Models: once when the term starts. After that, the offline nodes (target or source) that the rows a pass had to leave are waiting for are kept in the term's memory, and the routing tick queues a takeover only when a node event names one of them (`flushEventRoutes`); other node events read nothing and queue nothing. An operator's start or retry takes a row over at once.

3. **A takeover does not stop the original transfer; it keeps it.**
   - First it checks whether the result already arrived: for an image, it asks the target node whether it has the image, and if so marks it ready.
   - Then it starts again from the source node and at the rate the row records. If the original transfer's receiver is still on the target node, it answers the new listen "in progress" with its own transfer id.
     - Images: the target registers receivers by image, so the answer may come from another receiver (a path probe, or a transfer another coordinator runs). **The receiver is kept only when that id equals the row's original transfer id**, and ownership moves to the original id; any other receiver still counts as a busy target, and the takeover fails. An image takeover first claims the row under a new id and switches it back to the original id once the listen answers; a result the original receiver reports in that window is dropped because its id does not match, which costs one more transfer (when the result was "ready") or a confirmation wait followed by the code.
     - Models: the copy resumes under the original id. The target registers receivers by model file, so the answer always comes from this row's receiver, and it is kept whatever its id (as before this change).
   - A model's resume is a conditional write (`ResumeModelSyncIfActive`: it writes only while the row is still `syncing` under that transfer id, and keeps the received counters), so a target verdict that arrived after the row was read is not overwritten.
   - If the receiver is gone, the transfer starts again from the original source at the original rate.

4. **A kept receiver is judged alive by its progress.** Once a receiver is kept, this process cannot know whether the source is still sending. The confirmation wait counts from the receiver's last progress: while its received bytes keep changing, the timer restarts; after a whole confirmation wait (`imageTransferConfirmWait` for images, `modelSyncConfirmationTimeout` for models, both 2 minutes) with no change and no verdict, the receiver is stopped, and the transfer ends with `PEER_TRANSFER_INTERRUPTED`. The stop is there so that a later retry starts from scratch; the agent releases the receiver only once its receive returns, so a retry that comes right after it and meets a receiver still stopping keeps it again, sees no progress, and ends with the code again after one confirmation wait. For models this rule applies to every kept receiver, not only at a takeover: no run of this term drives it, so its coordinator is not in this term either.

5. **A source that does not come back ends the transfer with a code, and it can be retried.** If the row's recorded source node is offline at takeover, it gets 1 minute to come back (for a model, counted per row from when this term first saw it waiting). If it is still away, an image becomes `failed` and a model becomes `download_required`, both with `transfer_error_code` `PEER_TRANSFER_INTERRUPTED`, keeping the original source and rate for a retry. An operator's manual retry does not wait. Under this decision the code is used only when the source node really is offline; a source that is online but no longer has the image, or a takeover that keeps failing for the whole grace, gets wording without this code.

6. **A coordinator that has ended writes nothing and starts no new transfer.**
   - Models: `cancelAll` forgets all of the term's runs as it cancels them and records that the term has ended (cleared when the next term begins), so a confirmation timer it left finds no run and cannot fail a transfer that the next term resumed under the same transfer id. The transfer loop checks that mark and the term's context under the `modelSyncRuns` lock; an operator's start does not carry the term's context, and it too cannot register a run after `cancelAll`.
   - Images: when the session epoch ends (this process stops serving the nodes, for example on a leader's step-down), the transfer is cancelled and the coordinator writes no failure, leaving it for the next server that holds the target's session to take over; an operator's cancel still records its own outcome.

7. **New code `PEER_TRANSFER_INTERRUPTED`** (`messages.ErrorPeerTransferInterrupted`), with en/zh text in the same change; the image error code table in the API reference lists it.

## Options Not Taken

- **Stop the original receiver at takeover, then start again under a new id.** The stop RPC answers "stopping" first, and the receiver leaves the registry only once its receive returns, so the new listen right after it meets the receiver and ends up keeping the receiver it just stopped; it also throws away data the source may still be sending.
- **Keep using `updated_at`, but exclude the inventory refresh.** `updated_at` means the row was written, not that there is a coordinator; excluding one kind of write leaves the same problem for the next kind.
- **Persist the coordinator (holder id, lease).** That adds a persisted fact and a renewal write per transfer in flight per period, while "does a coordinator in this process hold it" is answered in memory, and only one server holds the target's session.
- **Have the agent end the transfer itself when it loses the server.** The agent cannot tell a brief disconnect from a server that is gone for good, and a protocol change would also have to handle old and new agents running together.

## Cost (at 1000 Nodes / 3000 Instances)

- Models: one query for `state = syncing AND acquisition = peer` when a term starts (on `idx_model_files_state`; few rows are in flight). On node events, the routing tick checks only the in-memory set of awaited nodes in the term and reads nothing; a takeover pass is queued only when an awaited node comes back. The routing tests that CI guards (`TestReconnectStormCostsReadsPerTickNotPerEvent` and others) are unchanged.
- Images: the takeover runs on the existing reconnect and stall watch paths, with one `ImageExists` question per row, and adds no periodic work.
- No new table, column or persisted fact.

## Verification

- Deterministic tests that fail on master and pass with the fix: in the controller, `TestTheNextTermTakesOverAnOperatorsPeerSyncTheEndedTermLeftSyncing`, `TestTheNextTermAdoptsAReceiverThatOutlivedTheEndedTerm`, `TestAnAdoptedModelReceiverThatStopsReceivingBecomesRetryable`, `TestARetryOfAPeerSyncAnEndedTermLeftSyncingStartsItAgain`, `TestATakenOverPeerSyncWhoseSourceStaysAwayBecomesRetryable`, `TestATakenOverPeerSyncResumesWhenItsSourceReconnects`, `TestAnEndedTermWritesNothingAboutItsCopies`; in the hub, `TestAReconnectTakesOverAPeerImageCopyWhoseDriverIsGone`, `TestAReconnectCopiesAgainWhenTheOldReceiverIsGone`, `TestAnAdoptedImageReceiverThatStopsReceivingFailsRetryably`, `TestATakeoverDoesNotAdoptAnotherReceiver`, `TestATakeoverFindsTheImageAlreadyOnTheTarget`, `TestAStartOnAPeerImageCopyWhoseDriverIsGoneCopiesAgain`, `TestAPeerImageCopyWhoseDriverIsGoneFailsWhenItsSourceStaysAway`. Guards of behaviour that does not change (they pass on master too): `TestAReconnectLeavesAPeerImageCopyThisProcessDrivesAlone`, `TestATakeoverPassLeavesTheTermsOwnCopyAlone`, `TestATakeoverFromAStaleListLeavesAVerdictAlone`, the routing tick's `TestOnlyANodeATakeoverWaitsForQueuesAPassAtTheTick` and the existing `TestReconnectStormCostsReadsPerTickNotPerEvent`, and `TestAnEndedSessionEpochWritesNothingAboutItsImageCopies`. The tests' stand-in for the target node answers as a real agent does: while a receiver is still there, a listen answers "in progress" with its own id, and a stop answers first and releases the receiver a little later.
- In the control-plane cluster handover matrix (the handover tests in `internal/server/cli`, tags `dqlite,hamatrix`, as they land with their PR), GWKS-778's `E14/C8` and `E9s/C8` and GWKS-779's `E10/C7` are removed from the known-open list and pass under the strict rule.
- Real cluster: kill the leader during an operator's model sync and during a peer image sync; the transfer is taken over (kept or started again) or ends with `PEER_TRANSFER_INTERRUPTED`, and no row stays `syncing`.

## Consequences

- "Retry and Recovery" in `docs/how-to/peer-sync-models.md` describes the takeover, and the two-minute rule is gone.
- While the target node is connected, a transfer whose coordinator disappeared is always taken over or ends with a code, and can then be retried. Worst case: the source's 1-minute grace (for images, checked on the stall watch's 30-second ticks, so up to about 1.5 minutes) plus the progress check after a receiver is kept (checked once per confirmation wait, so 2 to 4 minutes after the last progress).
- If the target node never comes back, an image row ends by the existing 15-minute silence rule; a model row stays `syncing` until the target returns or an operator cancels, as other model states do while the target is offline.
- New kinds of peer transfer follow the same rule: liveness is whether a coordinator in this process or term holds it, the server holding the target's session takes it over, and it keeps the original receiver and watches its progress.

<!-- translation-source-sha256: 8e27fda9878b2028db336f767034dabf99401ab21d5d428743f1fb8edd90b671 # ADR 0127: A Peer Copy Is Held by the Process That Coordinates It; When the Coordinator Is Gone, the Server Holding the Target Node's Session Takes It Over, Keeps the Original Transfer, and Judges It Alive by the Receiver's Progress -->
<!-- translation-source-sha256: 22224950db2352068186ff9c5dc9a15dc36a37f626c8e2ac60bb78dd20aa3661 ## Background -->
<!-- translation-source-sha256: 83bc03f924c1669fc7d7dfaf42eaab8974b0b927ae4ba5a6f6e60bb0c82130ab ## Decision -->
<!-- translation-source-sha256: cbd004cdd87a898c3f53ba583853926e410c0c8f5643ff96091520aa1cb4fe2f ## Options Not Taken -->
<!-- translation-source-sha256: b74d1b3f228c5f02e4129da07ac5a5556cd7d4db5a3fd69ec561def46dad4468 ## Cost (at 1000 Nodes / 3000 Instances) -->
<!-- translation-source-sha256: 036f94d36eacbff1603411708bf48ad24982193a265e7709363fa8efb2a7ce89 ## Verification -->
<!-- translation-source-sha256: 9a06e36f7a4870255b99c53cee3909784cc684c50ad5a5ff99da0d2601c61df8 ## Consequences -->
