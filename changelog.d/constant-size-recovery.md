The host's recovery file now holds the accepted state and the latest accepted
entries, in place of every entry since the first start. Its size, the time of a
publication and the time of a start follow what is published, not how long the
host has run. A restart from the kept state builds what a replay of every entry
builds. An asset that several instances publish on also keeps its state without
every choice of them, so any of them can move to other configured assets. The
number of those states doubles with each instance that has published on the
asset, and with it the size of the file and the time of a publication.
`semreg.PublicationKernel` gains `AcceptedState`,
`RestoreState` and `CurrentID`, and `sources.Table` gains `Entries` and `Restore`.
[Kernel contract](https://github.com/Project-Helianthus/helianthus-docs-semantic/blob/main/api/v1/kernel.md#kept-state-and-replay)
