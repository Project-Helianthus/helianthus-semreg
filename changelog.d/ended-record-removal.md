An instance keeps publishing however often the host restarts and however often
a child behind it is lost and admitted again. Applying an accepted batch now
removes the source epochs that had ended, with their bindings, identity links,
services, capabilities, publication cursors and generation fences, and the
ended bindings of a current epoch, once no current record and no observation
within its retention refers to them. The limits keep their numbers and apply to
the state after removal, so a state directory that already holds 32 ended
sources publishes again on its next start. A removed cursor recognizes no
replay. A batch whose header names an epoch that is neither held by the asset
nor declared by the batch is refused with `stale_source_epoch`, and the host
refuses a late batch of a removed epoch with the same error.
[Kernel contract](https://github.com/Project-Helianthus/helianthus-docs-semantic/blob/main/api/v1/kernel.md#removal-of-ended-records)
