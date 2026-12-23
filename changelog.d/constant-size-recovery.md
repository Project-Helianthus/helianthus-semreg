The host's recovery file now holds the accepted state and the latest accepted
entries, in place of every entry since the first start. Its size, the time of a
publication and the time of a start follow what is published, not how long the
host has run. While no instance has moved, a restart from the kept state
builds what a replay of every entry builds. The host keeps one state for each
asset, however many instances have published on it. An instance that has moved
to another configured asset is withdrawn from the old one at the start: nothing
current of it stays there, the other instances keep what they published, and the
snapshot revision may be higher than after a replay of every entry, never lower.
`semreg.PublicationKernel` gains `AcceptedState`, `RestoreState`, `CurrentID`,
`WithdrawSource` and `SnapshotWithout`, and `sources.Table` gains `Entries` and
`Restore`.
[Kernel contract](https://github.com/Project-Helianthus/helianthus-docs-semantic/blob/main/api/v1/kernel.md#kept-state-and-replay)
