Each signed power, current and power factor element now names one positive
direction for every source, given by a `supplies` relation definition. The
catalog gains `evse.relation.connector_supply`, `evse.ac.total_active_power` and
`evse.vehicle.ac_power` are signed, and the catalog has no
`native_convention` form: the constant `graph.SignNativeConvention`, the
`NativeConvention` members of `graph.SignReference` and `graph.LensSign`, and
the sum reason `native_convention` are removed. A source that states no
direction is published with `quality.reason.direction_unstated`
(`semreg.ReasonDirectionUnstated`); the value stays published and the fact, the
stored publication and the lens result carry the mark. `graph.SumMembers`
withholds with `direction_unstated` when such a value would be added to a
converted value or across sources or assets, and marks a sum of such values
from one source and asset with `direction_unstated`. A driver converts its
source to the direction of the element or publishes the mark.
[Graph contract](https://github.com/Project-Helianthus/helianthus-docs-semantic/blob/main/api/v1/graph.md)
