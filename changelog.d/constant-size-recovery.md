The host's recovery file now holds the accepted state and the latest accepted
entries, in place of every entry since the first start. Its size, the time of a
publication and the time of a start follow what is published, not how long the
host has run. A restart from the kept state builds what a replay of every entry
builds. An asset that several instances publish on also keeps its state without
one of them and with only one of them, so an instance can move to another
configured asset. When four or more have published on an asset and two or more,
but not all but one, have moved off it, no kept state holds the rest: the asset
is not restored, the instances that stayed publish it again, and what was kept of
it is dropped with the first publication. `semreg.PublicationKernel` gains `AcceptedState`,
`RestoreState` and `CurrentID`, and `sources.Table` gains `Entries` and `Restore`.
[Kernel contract](https://github.com/Project-Helianthus/helianthus-docs-semantic/blob/main/api/v1/kernel.md#kept-state-and-replay)
