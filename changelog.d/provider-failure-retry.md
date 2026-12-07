SemReg retries terminal background provider failures under the instance plan's
retry policy. Plans with neither a positive retry budget nor a persistent phase
still report `FAILED` with reason `PROVIDER_UNAVAILABLE`.
