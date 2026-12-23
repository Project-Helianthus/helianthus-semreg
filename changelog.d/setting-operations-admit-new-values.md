A setting operation now admits a new value. A capability constraint on a value
that the operation sets records what the owner observed, so admission checks the
arguments against the declaration of the operation and the setting route
supplies the limits. Until now only the value that was already there was
admitted for most setting operations of the thermal, PV, storage and EVSE packs,
and `equipment.operation.set_label` was refused. These stay conditions: the
command of the two DHW one-time overrun capabilities, a published charge or
discharge limit of `storage.capability.set_charge_limit` and
`storage.capability.set_discharge_limit`, the supported choices of a mode, and
the advertised counts of the EVSE vehicle coordination capabilities. Equipment
and Energy Management admission now refuses an empty argument list and names a
missing or undeclared argument. Drivers need no change. A setting route that
publishes no limits now passes a value of the declared type and unit to its
executor, within the bounds of the field, so the executor or the route limits
must cover the range of the device. Rolling it back restores equality
admission.
