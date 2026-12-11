SemReg v1 drivers can register retained native observations through the optional
`ObservedNativeRegistry` port. Tree reads keep the sample's freshness, receipt
time and age alongside the existing native member declaration. Scalar readers
continue to return their encoded value through `NativeRegistry`.
