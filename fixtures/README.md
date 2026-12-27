# Compatibility fixtures

This directory contains versioned, public compatibility fixtures
for protocol-neutral semantic contracts.

The declarations in the PV, storage, EVSE, thermal and infrastructure fixtures
are byte copies from the
[declared native mapping revision](https://github.com/Project-Helianthus/helianthus-docs-semantic/commit/a122f5120c0c028ac98571c43c4733be8ea88dd7).

[`v1/pv-inverter-pack-vectors.json`](v1/pv-inverter-pack-vectors.json) is a
byte-for-byte copy of `api/v1/packs/pv-inverter-acceptance-vectors.json` from
`Project-Helianthus/helianthus-docs-semantic`, as edited in place for the SI
units; its SHA-256 is
`a1a55acafdad6f2f65490cc310d384a3d82dbc702fdad92c52b2caee75bafb43`.
The generated energy is in `unit.joule` with a maximum of 3.6 × 10^18 and the
inverter temperature in `unit.kelvin` from 223.15 to 473.15. Per-phase
apparent power and reactive power, and per-string `pv.dc.energy` in
`unit.joule` with the same bounds as generated energy, are in the copy.
The inverter totals `pv.ac.aggregate_apparent_power` in `unit.volt_ampere`
from 0 and `pv.ac.aggregate_reactive_power` in `unit.volt_ampere_reactive`,
signed, are on `pv.dimension.inverter` with the magnitude bound of
`pv.ac.aggregate_active_power`, and the inverter read descriptor lists them.
The day, month and year yields `pv.energy.yield_day`, `pv.energy.yield_month`
and `pv.energy.yield_year` are in `unit.joule` on `pv.dimension.system` with
the bounds of generated energy, and the system read descriptor lists them.
`pv.limit.active_power_ratio` is in `unit.ratio` from 0 to 1 on
`pv.dimension.inverter`, and the inverter read descriptor lists it; the
active-power limit operation still names only the watt limit.
Nothing derives string energy from generated energy. The PV pack tests
compare every field of the copy (identifier, kind, unit, dimension, bounds and
symbols) with the validator table.
Its five relation definitions use the shared encoding (`from`, `to`,
`cardinality`, `order`) and each declares `one_to_many`.
The static eeBUS row records declared inbound data qualification.
The fixture creates no route, authority, or live operation.

[`v1/storage-bms-pack-vectors.json`](v1/storage-bms-pack-vectors.json) and
[`v1/storage-bms-contract-tables.json`](v1/storage-bms-contract-tables.json)
are byte-for-byte copies of `api/v1/packs/storage-bms-acceptance-vectors.json`
and `api/v1/packs/storage-bms-contract-tables.json` from
`Project-Helianthus/helianthus-docs-semantic`, as edited in place for the SI
units, for `helianthus.pack.storage@1.1.0`; their SHA-256 values are
respectively
`02aba587c6c171db52bce38d4829e237bcf7d40a8a2df30b90d4189370627cac` and
`46cb51c53e6058cb3b5ae7c4c7bd89c90fd1fd516a64a2ea8e06bb09d6bd3905`.
[The storage owner bounds](https://github.com/Project-Helianthus/helianthus-docs-semantic/pull/320)
add six routing vectors. The runtime executes them with owner-advertised limits
for both charge and discharge, and admits a new value over a published limit.
A published limit is an observation, as
[helianthus-docs-semantic #520](https://github.com/Project-Helianthus/helianthus-docs-semantic/pull/520)
states.
The battery time remaining and time to full
(`storage.state.time_remaining` and `storage.state.time_to_full`) are in
`unit.second` on `storage.dimension.pack`, with empty bounds
([units of the Matter quantities](https://github.com/Project-Helianthus/helianthus-docs-semantic/pull/511)).
State of charge and state of health are in `unit.ratio` from 0 to 1. The two
energy counters and the three energy capacities (`storage.energy.remaining`,
`storage.energy.usable_capacity` and `storage.energy.nominal_capacity`) are in
`unit.joule` on `storage.dimension.pack`, each with a minimum of 0 and no
maximum. The pack and cell temperatures are in `unit.kelvin` with a lower
bound of 0, and the two capacities stay in `unit.ampere_hour`. Nothing in the
pack derives a joule capacity from an ampere-hour capacity. The storage pack
tests compare every field of both copies
with the validator table.
The six relation definitions of the contract tables use the shared encoding
(`from`, `to`, `cardinality`, `order`).
The static rows record declared inbound eeBUS and Growatt CAN V1.04 data
qualification. These files create no route, authority, or live operation.

[`v1/evse-pack-vectors.json`](v1/evse-pack-vectors.json) is a byte-for-byte
copy of `api/v1/packs/evse-acceptance-vectors.json` from the merged
[QR10 semantic contract](https://github.com/Project-Helianthus/helianthus-docs-semantic/pull/302),
including the later [grouped settings](https://github.com/Project-Helianthus/helianthus-docs-semantic/pull/330)
and [compound curve settings](https://github.com/Project-Helianthus/helianthus-docs-semantic/pull/334).
The pack tests verify the fixture digest.
The session and lifetime energy are in `unit.joule` with a maximum of
3.6 × 10^18. `evse.limit.allocated_current_phase` is in ampere on the phase
dimension, with the same bounds as the connector allocation, and the
connector operation still names only the connector field. The EVSE pack tests
compare every field of the copy with the validator table.
The runtime executes the phase-current vectors for the allocated and
recommended settings, including explicit state, optional inactive magnitude
and phase-scoped readback. Vehicle coordination vectors exercise scoped
curve and tariff patches, keyed deletion, grouped and compound readback, and
separately observed demand and plan readings.
The vehicle diagnosis vectors cover CEM, Energy Guard and Energy Broker,
including role-specific heartbeat timeouts, separate vehicle and role selectors,
and omitted, explicitly empty and supplied error text.
The copy declares `evse.relation.connector_supply`, the `supplies` relation
from a connector to a vehicle that names the positive direction of the charger's
signed values ([signed power direction](https://github.com/Project-Helianthus/helianthus-docs-semantic/pull/504)).
`evse.vehicle.approximate_efficiency` is in `unit.metre_per_joule`
([units of the Matter quantities](https://github.com/Project-Helianthus/helianthus-docs-semantic/pull/511)).
The EVSE pack tests execute all fourteen static catalog vectors, including the
five-domain catalog, relation and Portal metadata, operation safety, Tesla,
eeBUS, Matter, and counter-policy boundaries. The static eeBUS row records
declared inbound data qualification. The fixture creates no relation instances,
senders, routes, consumer APIs, persistence, or live authority.

[`v1/thermal-hvac-pack-vectors.json`](v1/thermal-hvac-pack-vectors.json) is a
byte-for-byte copy of `api/v1/packs/thermal-hvac-acceptance-vectors.json` from
`Project-Helianthus/helianthus-docs-semantic`, as edited in place for the
accepted thermal placement and [room supported modes](https://github.com/Project-Helianthus/helianthus-docs-semantic/pull/343) and [circuit-scoped one-time DHW overrun](https://github.com/Project-Helianthus/helianthus-docs-semantic/pull/347)
and [addressed room heating setpoints](https://github.com/Project-Helianthus/helianthus-docs-semantic/pull/351), [addressed room cooling setpoints](https://github.com/Project-Helianthus/helianthus-docs-semantic/pull/355), [addressed DHW temperature setpoints](https://github.com/Project-Helianthus/helianthus-docs-semantic/pull/357), [supported HVAC mode capability choices](https://github.com/Project-Helianthus/helianthus-docs-semantic/pull/361), and [independent DHW circuit one-time loading commands](https://github.com/Project-Helianthus/helianthus-docs-semantic/pull/364). The thermal fixture is pinned to the state merged by
[helianthus-docs-semantic #476](https://github.com/Project-Helianthus/helianthus-docs-semantic/pull/476),
which reconciles the Gree thermal candidate qualification with the five managed
observations. The Gree candidate stays a candidate with unknown loss. The copy
also holds the two hot-water boost events, `thermal.capability.read.pump` and
the event vectors of the
[catalog events and string relation](https://github.com/Project-Helianthus/helianthus-docs-semantic/pull/517).
The direct room setpoint vectors are those of
[helianthus-docs-semantic #520](https://github.com/Project-Helianthus/helianthus-docs-semantic/pull/520):
a temperature off the step is sent as requested.
Its SHA-256 is
`ac41d4ffb2ffcd59a729fe470b42afe9e2141c0e9b93e3864a6f14040a5c89b9`;
`TestThermalMachineFixtureVectors` compares the digest of the copy with the
digest of the approved preimage it holds. The fixture declares 295 fields, twenty-one
resource dimensions, twenty-one services, ninety-five capabilities and fifteen relation
definitions. The ten overrun statuses `thermal.overrun.<type>` are symbols on
`thermal.dimension.system` with the statuses `active`, `finished`, `inactive`
and `running`. The occupied and unoccupied heating and cooling setpoints are
in `unit.kelvin` on `thermal.dimension.zone` with the setpoint bounds, and
`thermal.mode.system` has nine symbols. Pump speed is in
`unit.reciprocal_second` from 0 to 1000 on `thermal.dimension.pump`, which
`thermal.service.pump` keys and `thermal.portal.read.pump` reads; valve
position is a 0 to 1 `unit.ratio` on `thermal.dimension.terminal_unit`.
`thermal.capability.read.pump` reads the pump service, and the set-temperature
and set-mode operations keep their single arguments.
Addressed DHW temperature adds the exact `thermal.dimension.dhw_setpoint`
qualifier to the current DHW circuit.
The thermal pack tests execute all nineteen static catalog vectors and compare
every field, dimension, service, relation and capability with the validator
tables. The static eeBUS row records declared inbound data qualification. The
fixture creates no topology or relation instances, Portal implementation,
routes, consumer APIs, or live authority.

[`v1/infrastructure-pack-vectors.json`](v1/infrastructure-pack-vectors.json)
is a byte-for-byte copy of
`api/v1/packs/infrastructure-acceptance-vectors.json` from
`Project-Helianthus/helianthus-docs-semantic`, as edited in place for the SI
units. Its SHA-256 is
`c73e771ac6aed2a64b980e9d78451d1650fc3f900f650e67e6645e56a9e96cb1`.
The harmonic current is in `unit.ampere` and the harmonic phase in
`unit.radian`, positive when the phase leads
([units of the Matter quantities](https://github.com/Project-Helianthus/helianthus-docs-semantic/pull/511)).
The import and export energy are in `unit.joule` with a maximum of
3.6 × 10^18. Line-to-line voltage is `infrastructure.ac.voltage_line_line`
on `infrastructure.dimension.line_pair`, with that dimension, its service
and its read descriptor. Phase voltage stays on the phase dimension. No
read capability is added for the line-pair service.
`infrastructure.energy.self_consumption` is in `unit.joule` on
`infrastructure.dimension.meter` with the bounds of import energy, and the
meter read descriptor lists it. `infrastructure.power.pcc` is a signed
quantity in `unit.watt` from -10^7 to 10^7 and
`infrastructure.limit.fallback_power` is in `unit.watt` from 0 to 10^7, both
on `infrastructure.dimension.grid_connection` and listed by its read
descriptor. No capability, operation or effect rule is added.
The infrastructure pack tests pin its source and execute every accepted static
catalog vector. The copy also holds `grid_measurement_vectors`, which describe
the passive grid read; this repository has no such read and does not execute
them. The static eeBUS row records declared inbound data
qualification. The fixture creates no relation instances, Portal composition,
routes, or operations.

[`v1/equipment-pack-vectors.json`](v1/equipment-pack-vectors.json) is a
byte-for-byte copy of `api/v1/packs/equipment-acceptance-vectors.json` from
`Project-Helianthus/helianthus-docs-semantic`. Its SHA-256 is
`37286291600e4dd65e374d41d76b442e88322d8e45faf8b5e9c57f5f0a0ad354`.

[`v1/energy-management-pack-vectors.json`](v1/energy-management-pack-vectors.json) is a
byte-for-byte copy of `api/v1/packs/energy-management-acceptance-vectors.json` from
`Project-Helianthus/helianthus-docs-semantic`. Its SHA-256 is
`4d63ea3a1798fbd06668aa38612d47f0de77cab0415619553d00f55850a7f91f`.
The two grid carbon intensities are in `unit.kilogram_per_joule`, and the
appliance, power series and direct control power fields are signed
([units of the Matter quantities](https://github.com/Project-Helianthus/helianthus-docs-semantic/pull/511)).
`energy.tariff.component_threshold` names no unit of its own: its unit is
the one of its tariff.

[`v1/foundation-vectors.json`](v1/foundation-vectors.json) copies the 30
foundation-relevant vector entries from the merged semantic v1 contract at
`Project-Helianthus/helianthus-docs-semantic@b16667d719defc7b0fef0400ee3ad387469018ac`.
Tests execute 27 foundation vectors, including the implemented BASE publication
and snapshot behavior. K-POS-005 is executed directly from this copied vector.

[`v1/symbol-set-vectors.json`](v1/symbol-set-vectors.json) copies K-POS-028 and
K-NEG-075 from `api/v1/acceptance-vectors.json` of
`Project-Helianthus/helianthus-docs-semantic`: an empty symbol set keeps its
`symbols` member, and a `symbols` value without the member is `invalid_value`.
The SHA-256 of the whole source file is
`fdbbfbc2d505e4b6fd6ce90f51be5bec88991781b69a594a97ff9c73e13315ba`;
the fixture manifest carries the same value.

[`v1/evaluation-selection-vectors.json`](v1/evaluation-selection-vectors.json)
copies K-POS-019, K-POS-025, and K-NEG-056 through K-NEG-065 from the docs issue
#6 correction accepted at
`Project-Helianthus/helianthus-docs-semantic@da5ab4415d3bec73f9572aec1c495a6cdcbcba47`.
Its source manifest pins both that commit and the exact corrected
`acceptance-vectors.json` bytes by SHA-256. Tests decode and execute the complete
snapshot, evaluation, selection, and named mutation inputs.

The three CapabilityInstance admit vectors in the foundation fixture, K-NEG-014,
K-NEG-015, and K-NEG-048, execute in `semreg/v1/operation`
(`TestCapabilityAdmissionFoundationVectors`) through publication and guarded
admission, with exact error and unchanged-state assertions.

[`v1/projection-compatibility-vectors.json`](v1/projection-compatibility-vectors.json)
copies exactly K-POS-016, K-POS-017, K-NEG-024, K-NEG-025, and K-NEG-037 from
the accepted semantic v1 source, with immutable source commit, path, SHA-256,
selection, and count metadata. The projection package runs each through its
public report or alias boundary with exact accept/reject assertions. It covers
the protocol-neutral base records only; it does not claim a mapping, native
route, or INT-05 completion.

[`v1/publication-vectors.json`](v1/publication-vectors.json) pins deterministic
publication scenarios to the same accepted documentation revision. The matching
Go fixtures exercise initial publication, patch retention, withdrawals, replay
and conflict rejection, source retirement, generation supersession, graph
cascade, conflict reconciliation, bounds, dangling references and deep-copy
isolation.

[`v1/coherent-revision-vectors.json`](v1/coherent-revision-vectors.json) adds
six synthetic S1c scenarios against `helianthus.semantic.kernel/v1`, derived
from the accepted publication contract identified by
[`v1/publication-vectors.json`](v1/publication-vectors.json). The matching runner
expands the scenario inputs with existing synthetic typed publication helpers;
this is a local supplement, not a byte-for-byte documentation fixture. It pins
two candidate-linked bindings on one asset, canonical fan-out order, coherent
revision vectors, retirement of only the second binding and its lifecycle
closure, deterministic bytes, and unchanged historical state. Negatives use the
existing successor-revision, asset ownership, dangling-reference and unique-ID
rules. Binding revisions are local counters, not semantic revision timestamps;
no new numeric comparison between those counters is introduced. Synthetic
public evidence records describe test data only: they prove no native facts or
qualification. This adds no mapping, gateway composition, API, family admission
or broader INT-05 migration completion.

[`v1/kernel-fork-acceptance.json`](v1/kernel-fork-acceptance.json) is a
byte-for-byte copy of `api/v1/kernel-fork-acceptance.json` from accepted
`Project-Helianthus/helianthus-docs-semantic@a435dba83f227c3d0ae83ca13611388132efd2e5`.
Its SHA-256 is
`65aaf62ac1ca00350c8b0283ae1c06cfd2ef4d09b618d27c689ac66946b19155`.
The matching Go tests execute all seven fork scenarios against detached,
in-memory kernel state only; the fixture creates no persistence, lifecycle,
gateway, transport, or live operation.

[`v1/compatibility/canonical-pv-v1/`](v1/compatibility/canonical-pv-v1/) is the
test-only canonical-PV v1 migration comparator. Its manifest pins the retained
`helianthus-ebusreg@738142f` donor and the byte-for-byte one-fact gateway golden
fixture at `helianthus-ebusgateway@f5cd9c5`, including SHA-256 values. The
separate synthetic mapper witness is explicitly labeled and pinned to the
gateway mapper/test sources. The harness executes the SemReg publication,
evaluation, PV validation, canonical JSON and projection APIs; its fourteen-row
table accounts for eight exact, three transformed and three withheld outputs
with loss and legacy-path rollback treatment. The pinned producer witness
freezes the three withheld native IDs as aggregate current plus events 1 and 2;
it does not synthesize aggregate current or event semantics. It creates no native mapping,
route, authority, persistence, gateway output, or consumer cutover.
The mapper witness keeps its bytes and the donor's units, kilowatt-hour and
degree Celsius. The harness converts them exactly to the SI units of the PV
pack before validation (a kilowatt-hour times 3 600 000 is a joule, a degree
Celsius plus 273.15 is a kelvin), checks that the conversion returns the donor
value, and requires the PV pack to refuse both donor units.

[`v1/operation-vectors.json`](v1/operation-vectors.json) retains the original 29
vectors selected by `coverage=operation`. The `release_vectors` group adds
synthetic cases for the rule-only wire form, exact alternatives, and
acknowledgement-only evidence. The tests pin the fixture bytes and exact vector
IDs. A strict loader rejects
duplicate JSON members and runs one named subtest for every selected vector,
asserting the exact stable result/error, rejection immutability, and a visible
typed-expansion digest. Exact typed EVSE admission/readback and precondition
expansions supplement the common harness, including revision-1-to-2 readback,
retained revision-1 evidence across an unrelated service change, replacement
generation 8, evaluated stale state, complete cross-pack fact ownership, the
60-second causal lifetime, and explicit ingress/egress entries. The matrix covers exact pack
ownership, immutable admission, causal and deadline checks,
candidate/capability eligibility, route ambiguity, generation guard claims,
bounded idempotency/retry retention, chronology, externally supplied dispatch
evidence, pack-owned effects and every terminal outcome. INT-06, not semreg,
owns the native lifecycle lock, current-generation recheck, callback, handle,
and release.

Operation vector fixture SHA-256: `b421fe530029a0f6a31d00e225d6461b21fab2063f775b6295580f655eff4f0c`

The operation package exposes `NewKernelWithOptions` for the fail-closed
retention bound and `RecordRejection` for stable structurally valid rejected
records. Its selection and compatibility-alias admission methods only reject
those presentation inputs with their accepted stable errors; they do not add
selection, alias, or native-routing authority.

Production capability packs, normative Matter/eeBUS/native mappings, Portal,
gateway/consumer integration, persistence, INT-06 lifecycle ownership, full
INT-05, software 0.7, security review, hardware readiness, and physical
validation remain separate work.

[`v1/retained-observation-acceptance.json`](v1/retained-observation-acceptance.json)
is a byte-for-byte copy of the accepted
[bounded retained admission fixture](https://github.com/Project-Helianthus/helianthus-docs-semantic/blob/main/api/v1/retained-observation-acceptance.json)
from docs-semantic #49, extending the sequential-lifecycle correction. The
fixture contains 41 scenarios; its inherited digest evidence remains unchanged.
The integrity test compares computed fixture bytes against a byte-array digest.

Contract `helianthus.semantic.kernel/v1` keeps wire records and operation
eligibility unchanged. New publication reserves retained history plus every
current observed instance under forty and existing fences plus distinct live
generation tuples under 128. Refreshes replace instances; inferred facts add no
observed debt. Expired current observations still reserve debt. Pruning history
requires a provable original expiry; unknown clocks never free room.

`PublicationKernel.RestoreAccepted` accepts a complete trusted accepted-batch log
into an empty kernel. Each entry includes its original explicit monotonic
publication context. It validates every historical transition, including digest,
source ownership, references, pack behavior, revisions and sequence, without
applying the new reservation rule to legacy intermediate states. Replacement of
live state is refused. Import is atomic and copies all state; accepted current-
tuple replay results and cursors are reconstructed. Persistence owners must
establish trust and completeness; this method does not authenticate a log.
`RetainedCapacity` reports committed debt and recovery/downgrade blockers;
it is never an admission token. Ordinary `Apply` always enforces capacity.
Legacy overcommit requires truthful expiry or evidenced explicit withdrawal.
Fencing is not guaranteed to recover legacy debt. More than 32 retained records
cannot be downgraded to the former implementation; preserve history and refuse
that downgrade until a reviewed compatible recovery makes it representable.

The gateway consumer described in #71 restores logs through detached kernels.
It must use the supported restore method for historical replay, then ordinary
`Apply` for new publication, and expose recovery blocked without claiming managed
startup readiness. This repository contains no production kernel caller outside
the root kernel; operation, projection, packs and catalog retain their existing
surfaces. No eBUS MCP or GraphQL representation changes are introduced. Gateway
startup, native-profile maximum proof and partial-child cleanup remain gateway
work; qualification and physical behavior remain Unknown.

The capacity runner expands all twenty-two admission and structural-restore
cases through typed kernel entry points. It covers the 127-fence plus one live
tuple boundary, two bindings sharing a tuple, successful restore at both
128-cursor boundaries, and atomic refusal of an additional observed or empty
generation. Structurally impossible imports leave an empty destination; they
are not admitted recovery-blocked states. The existing cursor and fence bounds
remain unchanged. Existing retained lifecycle, selection and operation exclusion
tests remain applicable. Synthetic fixtures establish no native qualification,
route, authority or physical proof.

[`v1/family-catalog-v1.json`](v1/family-catalog-v1.json) is the INT-05 family
catalog document. It holds the one family that names no vendor or protocol,
`infrastructure`, with its state (`unknown`), its reason (`no_producer`), its
composition (`not_composed`), its recorded verification level
(`not_tested_on_hardware`) and evidence references. SemReg stores no vendor
family row and no gateway composition record: each driver declares its own
families, with their state, verification level and composition evidence, through
the driver contract in `semreg/v1/driver`, and any host reads them through
SemReg. States come only from the semantic `Qualification` vocabulary;
"evidence-blocked", "no admissible profile" and NO_GO have no vocabulary value
and no reason, so they stay `unknown` or `candidate` and are named by the row's
`reason`. A row never creates a native mapping, route, authority or live
operation, and it carries no write-authority field and no default-deny rule.
`semreg/v1/catalog` decodes the document strictly and validates one family
record as a driver declares it with `Family.Validate`; its tests check
completeness, evidence and states.

Contract `family-catalog/v1` is defined by
`api/v1/family-catalog-v1.md` in
`Project-Helianthus/helianthus-docs-semantic@c576fa14be034901deaadf1e32b28c7719a68058`; the page is authoritative
and this summary follows it. The document has exactly the members `contract`,
`semantic_docs_pin`, `states` and `families`, all required, with no unknown or
repeated member at any object level (case variants of a member name count as repeated or unknown), no trailing data, and `semantic_docs_pin` requires
exactly 40 lowercase hexadecimal characters for its commit pin; the evidence
`owner` of a family is not checked for a commit pin, since other immutable
revisions are allowed. The document must hold every family of
`RequiredFamilyIDs` (today `infrastructure`): a required family missing from
the document and an unknown member of a `Family` object are rejected, while a
valid additional family that a driver declares is accepted, and there is no fixed
family count. A family has the required members `family_id`, `name`,
`native_owner`, `semantic_pack` (both may be empty strings), `state`,
`composition`, `reason`, `evidence` (at least one entry with non-empty `owner`,
`kind`, `locator`, `statement`), `composition_verified` and `verification`, and
the optional members `module` and `version`, each omitted when empty. `state` is
one of `candidate`, `qualified`, `unsupported`, `unknown`, `rejected`, and
`states` must equal that set exactly, each value once. A `qualified` row is
declared by the specification or public documentation its native owner pins and
bound at runtime: it has the reason `declared_by_specification` and a
`specification` evidence entry. `verification` is `tested_on_hardware` or
`not_tested_on_hardware`; it is a recorded level beside `state` and never changes
it, and `tested_on_hardware` needs a `hardware_test_record` evidence entry.
`composition` is `composed`, `composed_legacy`, `provider_local` or
`not_composed`. `module` and `version` are the composition evidence of the
registration of the driver that declares the family. Any claim other than
`not_composed` requires `composition_verified=true` and both `module` and
`version`. A `not_composed` row must have `composition_verified=false` and carry
neither `module` nor `version`; `false` means unverified, not asserted absent.
Evidence `owner` is
`Project-Helianthus/<repository>@<revision>` (immutable revision) or
`Project-Helianthus/<repository>#<number>` (issue or pull request thread, only
for kinds `issue` and `pull_request`; the validator here does not yet enforce
the two forms or required-member presence; these requirements are recorded on
the contract page). `kind` is an open, additive vocabulary; the validator names
`specification` and `hardware_test_record` through the constants
`EvidenceKindSpecification` and `EvidenceKindHardwareTestRecord`. `reason` is a
closed vocabulary defined on the page: `declared_by_specification`,
`specification_conflict`, `semantic_mapping_unknown`,
`unknown_pending_normative_source`, `no_producer`. Compatibility: the members
`verification`, `module` and `version`, the reasons `declared_by_specification`
and `specification_conflict`, the evidence kinds above and the removal of the
`gateway_composition` evidence kind and of the evidence-grade reasons are made in
place before the 0.7 release, with no contract revision bump and no alias. A new
`state` value still needs v2.

A family row may carry the optional member `further_semantic_packs`, added in
place before the 0.7 release: one or more exact `PackRef` strings, with no count
bound, naming the family's other accepted packs. It is omitted when empty (a
present empty array or `null` is rejected), is allowed only with a non-empty
`semantic_pack`, holds no repeated entry and no entry equal to `semantic_pack`,
and is in ascending byte order with `semantic_pack` sorting before every entry; a
row in any other order is rejected, not reordered. No pack of a row is primary,
and `Family.Packs` lists `semantic_pack` followed by the further packs. A row
that names six accepted packs is accepted. No row of this fixture carries the
member, so its row keeps its bytes, which `TestExistingRowsKeepTheirBytes`
checks by re-encoding the decoded document. The check that a row's packs include
the pack of every accepted mapping gate of its family is not in place yet.

[`v1/element-catalog-v1.json`](v1/element-catalog-v1.json) is a copy of
`api/v1/element-catalog-v1.json` from
`Project-Helianthus/helianthus-docs-semantic`, as accepted in
docs-semantic #76 and edited in place for the accepted thermal placement,
the four lens seeds, the two PV inverter totals, the thermal overrun
statuses, zone setpoints, pump and valve entries, the PV yield periods and
limit ratio, the infrastructure self-consumption, point-of-coupling power
and fallback limit, and the pilot accuracy, measurement-type and storage
current entries, and for the PV active power and EVSE allocated current
release declarations. The copy includes the two phase-state fields and
updated operation and effect entries accepted in [QR08](https://github.com/Project-Helianthus/helianthus-docs-semantic/pull/296), the vehicle coordination entries accepted in
[QR09](https://github.com/Project-Helianthus/helianthus-docs-semantic/pull/297),
and the vehicle peer diagnosis entries accepted in
[QR10](https://github.com/Project-Helianthus/helianthus-docs-semantic/pull/302).
The two supported room mode facts and the addressed room heating, room cooling, and DHW temperature setpoint qualifiers and entries follow the approved thermal pack.
The circuit one-time overrun start and stop capabilities and their effects follow the approved thermal pack.
The six QR10 admission records cite the companion issue in place of a
mutable evidence URL. This preserves strict catalog admission. The catalog
and affected pack fixtures reflect the removal of the storage, EVSE and
infrastructure interlock fields.
[Semantic contract update](https://github.com/Project-Helianthus/helianthus-docs-semantic/pull/376)
In the copy of the
[signed power direction](https://github.com/Project-Helianthus/helianthus-docs-semantic/pull/504)
change every signed power, current and power factor element names a `supplies`
definition as its positive direction, no entry carries `native_convention`, and
`evse.relation.connector_supply` is added.
In the copy of the
[units of the Matter quantities](https://github.com/Project-Helianthus/helianthus-docs-semantic/pull/511)
change the two storage battery times are added, and the electrical power that
an energy manager states, its power series and direct control, and that of a
heat generator are signed with `infrastructure.relation.feeder_circuit`.
In the copy of the
[catalog events and string relation](https://github.com/Project-Helianthus/helianthus-docs-semantic/pull/517)
change twelve events, `pv.relation.inverter_string` and
`thermal.capability.read.pump` are added, and photovoltaic strings are in the
energy plane.
The constant `graph.PinnedDigest` holds the fixture digest and
`graph.Load` requires those exact bytes. Every in-place edit of the source catalog moves the copy, this
digest, the constant, the root package's pinned catalog digest and the catalog
bytes embedded in `semreg/v1/graph` together. The catalog lists six planes,
seven core relation types, 2103 entries and ten lenses, and marks
`resource.site` as the installation root. It lists the identification schemes
`scheme.ieee.eui48` and `scheme.ieee.eui64`, both with issuer `none`. It has
no entry of disposition `unknown`; a test that needs an unknown entry sets one
by a stated mutation.
`semreg/v1/graph` decodes it strictly and checks rules CAT-1 to CAT-9 against
the accepted packs. Its tests apply one rejected mutation per rule and match
the relation and Portal entries against the copied pack vectors above. The
fixture creates no resource, relation instance, membership record, route or
authority.

[`v1/graph-acceptance-vectors.json`](v1/graph-acceptance-vectors.json) is the
`helianthus.semantic.graph.acceptance/v1` document copied byte for byte from
`api/v1/graph-acceptance-vectors.json` of
`Project-Helianthus/helianthus-docs-semantic` as merged by
[helianthus-docs-semantic #527](https://github.com/Project-Helianthus/helianthus-docs-semantic/pull/527).
That revision corrects `G-NEG-CAT-2`: it adds the energy plane to
`storage.relation.pack_string`, which the battery string kind does not admit.
Its SHA-256 is
`0579bd4ee763acafb1ef8a237d2eee041600213e218d0d4de67c61565ebc7cde`.
`TestGraphAcceptanceVectorsPin` in `semreg/v1/graph` checks the fixture
digest. The document records the catalog digest of the pinned catalog copy.
The active graph vectors use the synchronized digest in the header and lens
expectations.
The element catalog copy and `graph.PinnedDigest` are that pin. The document holds
105 vectors over 29 prior states, the coverage areas it lists and the operations
`construct_registry`,
`register_catalog`, `apply`, `assemble_cut`, `admit`, `list_resources`,
`traverse`, `retrieve_lens`, `sum_members` and `project`. Six `admit` vectors
whose input is `subject_check` are pinned by the shared harness.
For the storage placement cases, the harness orders the shared setup
resources by ID and supplies a synthetic current binding for the abbreviated
native origin in `G-NEG-REL-11`. The kernel evaluates the released placement
claims, including the gate-rule basis, against the registered catalog.
`TestVehicleCoordinationSubjectVectors` executes the two coordination cases
through the graph fact validator. `TestVehiclePeerDiagnosisCut` runs the
EVSE peer read vectors through publication and graph cut assembly. Four prior states
register the catalog with stated `set_disposition` mutations, each setting
one member entry to `unknown` with no plane, a reason and a tracking issue;
the harness applies them to a copy of the pinned catalog.
`TestGraphAcceptanceVectors` executes every other vector by identifier through
the public API. It adds only members the document leaves out, omits a present
empty graph collection, and decodes every record strictly. The storage-coupling
vectors `G-POS-REL-7`, `G-POS-REL-8`, `G-NEG-REL-6`, `G-NEG-REL-7`,
`G-NEG-REL-8`, `G-POS-RET-6`, `G-POS-RET-7` and `G-POS-RET-8` pass.
For `G-POS-RET-1` the harness follows the continuation, compares both typed
pages, and checks their ordered resources and record union against the unpaged
read. For the SUM-5 witness in `G-NEG-SUM-4`, it passes the supplied typed lens
result to `graph.SumMembers` and verifies the `mixed_sign_reference` refusal.
All records are synthetic and establish no native fact, qualification, route
or authority.

[`v1/direction-acceptance-vectors.json`](v1/direction-acceptance-vectors.json)
is a byte-for-byte copy of `api/v1/direction-acceptance-vectors.json` from the
merged
[signed power direction contract](https://github.com/Project-Helianthus/helianthus-docs-semantic/pull/504).
It states the positive and negative flow of ten device kinds and fifty vectors
over converted values and values whose source states no direction.
`TestDirectionAcceptanceVectors` in `semreg/v1/graph` checks the value, the mark
`quality.reason.direction_unstated` and the sign reference of each vector. Its
`matter_active_power` and `eebus` expectations belong to target consumers that
are not in this repository.

[`v1/certification-origin-vectors.json`](v1/certification-origin-vectors.json) holds
the `helianthus.semreg.certification-origin-vectors/v1` vectors of the declared
origin kind: a candidate whose value a document states carries origin kind
`declared`, no native source, epoch, binding or generation, no derivation, and
origin evidence with at least one reference of kind `certification`; that kind
is accepted on no other origin. `TestCertificationOriginVectors` in `semreg/v1`
executes them. All values are synthetic.

Fixtures must run from a standalone clone without private data, sibling
repositories, network access, or live I/O. Future compatibility fixtures must
identify each donor contract and immutable source revision, preserve native
evidence and unknown values, and record every accepted migration difference.
