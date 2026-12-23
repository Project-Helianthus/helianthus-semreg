A value of kind `symbols` now has 0 to 64 members, in the kernel and in every
pack. The empty set says that no member applies and is different from a missing
value: a driver publishes it to report that none of the listed faults is
present, and the next reading clears a fault that has gone away. It is encoded
as `"symbols":[]`; a value of this kind without the member stays
`invalid_value`. An empty list of supported modes offers no mode. `Value.Symbols`
stays a slice, where nil means that no set is present.
[Kernel contract](https://github.com/Project-Helianthus/helianthus-docs-semantic/blob/main/api/v1/kernel.md#type-value)
