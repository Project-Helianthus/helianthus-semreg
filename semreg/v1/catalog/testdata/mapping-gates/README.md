# Family catalog mapping coverage v1

The association has three inputs: the native owner, the actual registered
family ID, and the profile, selector or source binding documented for that
family. The conformance test first checks the inventory against the reviewed
associations. It then finds exactly one declaration by native owner and
family ID and requires inclusion of each exact versioned pack. A shared
pack supplies no evidence of an association. Additional valid declarations
and additional valid packs are allowed. The local infrastructure row is
read through the catalog decoder and carries no native gate association.
[Family catalog contract](https://github.com/Project-Helianthus/helianthus-docs-semantic/blob/main/api/v1/family-catalog-v1.md#packs-of-a-row)

## Descriptor export

[factory-descriptors.json](factory-descriptors.json) projects all 16
families returned by the registered constructors and validated with
`Descriptor().Validate()`. Each exported row carries `NativeOwner`,
`FamilyID` and the complete ordered result of `Packs()`.

| Owner | Public merge revision locator | Constructor |
| --- | --- | --- |
| CAN | [CAN registry PR #322](https://github.com/Project-Helianthus/helianthus-canbusreg/pull/322) | `driver.NewFactory()` |
| Modbus | [Modbus registry PR #711](https://github.com/Project-Helianthus/helianthus-modbusreg/pull/711) | `new(driver.Factory)` |
| eeBUS | [eeBUS registry PR #469](https://github.com/Project-Helianthus/helianthus-eebusreg/pull/469) | `driver.NewFactory()` |

To reproduce, archive the merge tree identified by each linked PR and use
that tree's Go module requirements with `GOWORK=off`. In each archived
module, run a small standalone Go program with `go run -mod=readonly`.
It imports that registry's driver package and calls the constructor above.
Take its descriptor, fail on a validation error, and project the three
fields for every family. Sort by native owner, then family ID, preserving
pack order and encoding an empty pack list as `[]`. Compare the resulting
family arrays with this fixture. The extraction ends at descriptor
validation. The offline test needs only the committed projection, mapping
inventory and SemReg catalog. This evidence concerns the public source trees.
Gateway release composition has its own acceptance issues.
[Gateway constructor registration](https://github.com/Project-Helianthus/helianthus-gateway/blob/main/cmd/gateway/drivers.go)

## Accepted mapping inventory

[accepted-mappings.json](accepted-mappings.json) records the associations
and pack requirements from the mapping documents and the owner checks.

| Modbus gate | Association to registered family | Required pack |
| --- | --- | --- |
| `growatt-bms-rs485-v202-storage-v1` | Read-only RS485 profile and its documented revision tuple to `growatt-bms-rs485-v202` | Storage 1.1.0 |
| `huawei-gateway-meter-infrastructure-v1` | The `smartlogger`, `sdongle` and `emma` meter paths match the qualification-card evidence of `huawei-smartlogger`, `huawei-sdongle` and `huawei-emma`, respectively | Infrastructure 1.0.0 |
| `huawei-luna2000-storage-v1` | The site battery association at EMMA and plant battery association at S-Dongle match `huawei-emma` and `huawei-sdongle` | Storage 1.1.0 |
| `huawei-sun2000-pv-v1` | The M3 SmartLogger and M1 S-Dongle monitoring profiles match `huawei-smartlogger` and `huawei-sdongle` | PV 1.0.0 |
| `tesla-gen3-wc3-24443-evse-current-limit-v1` | Profile `wc3_24_44_3` and its gate evidence match `tesla-gen3-evse` | EVSE 1.0.0 |

The PV gate records no admitted EMMA profile. The storage gate gives no
SmartLogger battery association. `growatt-protocol-ii`,
`sunspec-fronius-pv` and `tesla-legacy-fbe0-fde0` have no association
in these five gates. [Modbus owner association checks](https://github.com/Project-Helianthus/helianthus-modbusreg/pull/711)

The CAN storage gate requires Storage 1.1.0 for `v1_04` on
`growatt-bms-can-v104`, the four selectors `pcs.standard`,
`pcs.extended`, `pcs.gauge` and `pcs.parallel` on
`growatt-bms-can-pcs`, and `link` on `growatt-bms-can-link`. Gauge
telemetry uses the standard PCS selection, and the updated gate maps and
emits its fine count as the pack cycle count. The parallel cycle-counter
evidence remains Unknown. LINK maps cell extrema on the cell dimension
and emits no pack facts. Module reports, including the module-sourced
cycle count, are excluded from pack emission. These field dispositions
establish the scope of the mapping. Hardware qualification is separate.
[CAN family associations](https://github.com/Project-Helianthus/helianthus-canbusreg/pull/305)
[CAN cycle-count mapping](https://github.com/Project-Helianthus/helianthus-canbusreg/pull/306)

The `thermal.mapping.gree.vrf` record associates the `gree-vrf-can` family
with Thermal 1.0.0. The record is a partial read-only correspondence; the
check reads pack membership only and states no qualification or composition.
[Gree mapping](https://github.com/Project-Helianthus/helianthus-docs-semantic/blob/main/api/v1/mappings/gree-vrf-can-thermal-v1.md)

The `growatt-bms-can-common`, `growatt-bms-can-monitor` and
`growatt-bms-can-v108` families have no association in this inventory.

For `eebus-inbound`, take the distinct nonempty `fact` IDs from
`rows` and `qualified_aggregate_energy.rows` of the accepted inbound
mapping. Five native-only rows supply no catalog facts. The 60 distinct
IDs resolve against exact accepted element IDs in SemReg's embedded
element catalog. The catalog owners give EVSE 1.0.0 (40),
Infrastructure 1.0.0 (8), PV 1.0.0 (8) and Storage 1.1.0 (4).
The separate qualified `thermal.mapping.eebus` source binding requires
Thermal 1.0.0 for that same family.
[Inbound mapping](https://github.com/Project-Helianthus/helianthus-docs-semantic/blob/main/api/v1/mappings/eebus-inbound-v1.json)
[Thermal mapping boundary](https://github.com/Project-Helianthus/helianthus-docs-semantic/blob/main/api/v1/packs/thermal-hvac-v1.md#native-mapping-boundary)
[eeBUS owner check](https://github.com/Project-Helianthus/helianthus-eebusreg/pull/469)

## Mapping dispositions

| Mapping | Disposition |
| --- | --- |
| `thermal.mapping.ebus.companion` and the boiler flow-temperature limits proposal | The generic companion remains a candidate pending exact heating-profile and subject binding. The proposed boiler mapping leaves target-qualified bindings unresolved. Neither supplies a required pack association. [Thermal mapping boundary](https://github.com/Project-Helianthus/helianthus-docs-semantic/blob/main/api/v1/packs/thermal-hvac-v1.md#native-mapping-boundary) [Boiler proposal](https://github.com/Project-Helianthus/helianthus-docs-semantic/blob/main/api/v1/mappings/ebus-boiler-flow-temperature-limits.md) |

Family acceptance and deployment evidence remain tracked by
[Docs Semantic #66](https://github.com/Project-Helianthus/helianthus-docs-semantic/issues/66),
[Docs Semantic #67](https://github.com/Project-Helianthus/helianthus-docs-semantic/issues/67),
[Docs Semantic #68](https://github.com/Project-Helianthus/helianthus-docs-semantic/issues/68),
[Docs Semantic #69](https://github.com/Project-Helianthus/helianthus-docs-semantic/issues/69),
[Gateway #1535](https://github.com/Project-Helianthus/helianthus-gateway/issues/1535)
and [Gateway #1536](https://github.com/Project-Helianthus/helianthus-gateway/issues/1536).
