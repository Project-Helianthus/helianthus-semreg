The pinned catalog gives a unit to seven more quantities and a direction to
twelve more power elements. `storage.state.time_remaining` and
`storage.state.time_to_full` join the catalog in `unit.second`,
`evse.vehicle.approximate_efficiency` is in `unit.metre_per_joule`,
`infrastructure.ac.harmonic_current` is in `unit.ampere`,
`infrastructure.ac.harmonic_phase` is in `unit.radian`, and the two grid carbon
intensities are in `unit.kilogram_per_joule`. The packs admit a value of each in
that unit and refuse another unit, so `evse.operation.set_vehicle_efficiency`
now admits a value. `energy.tariff.component_threshold` has the unit of its
tariff and declares none, so no value of it is admitted yet. The `energy.esa`
power, power series and direct control power elements and
`thermal.measurement.electrical_power` are signed, positive for power that is
taken. A driver converts its source to that direction or publishes
`quality.reason.direction_unstated`. The catalog digest changes.
[Graph contract](https://github.com/Project-Helianthus/helianthus-docs-semantic/blob/main/api/v1/graph.md)
