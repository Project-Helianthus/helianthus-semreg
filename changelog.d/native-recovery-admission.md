An embedding host can opt into process-local native admission evidence using
`life.WithAdmissionObservation` at startup. The observation identifies each
driver start across automatic replacement and records guarded admission,
provider loss and retirement in order. A start lost while its publications
are held is retired before it can enter `RUNNING`.
