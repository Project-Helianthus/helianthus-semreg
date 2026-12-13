SemReg v1 drivers can use `driver.OncePerCapture` to share one immutable retained
snapshot across native member readers of the same driver instance and generation
in a tree capture. Each capture evaluates the shared source anew. Existing
readers and live reads keep their usual evaluation behavior.
