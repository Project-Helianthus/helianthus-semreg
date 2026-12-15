Embedding hosts can watch the lifecycle catalog from `Site`. Each read returns
a detached view and a signal for the next publication, including publications
that emit no lifecycle event. Several changes can be observed together on a
reread. Shutdown wakes pending readers and subsequent reads return a nil signal.
Watching one instance continues to report changes to that instance.
