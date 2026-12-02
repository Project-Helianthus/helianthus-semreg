package evse

import (
	"math/big"
	"sort"
	"strings"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/operation"
)

const (
	curveOperation         semreg.DefinitionID = "evse.operation.change_vehicle_power_curve"
	curveRecordsField      semreg.DefinitionID = coordinationPrefix + "curve.records"
	curveRemovedSlotsField semreg.DefinitionID = coordinationPrefix + "curve.removed_slots"
	curveSlotField         semreg.DefinitionID = coordinationPrefix + "key.series_slot"
	curveSlotCountMax      semreg.DefinitionID = coordinationPrefix + "curve.slot_count_max"
	curveCapability        semreg.DefinitionID = "evse.capability.change_vehicle_power_curve"
)

func validateCurveRecords(records []semreg.FieldRecord) error {
	var prior *semreg.Quantity
	for index, record := range records {
		fields := coordinationValues(record)
		slot := fields["key.series_slot"].Quantity
		if index == 0 && slot == nil {
			if err := validateCurvePeriod(record, fields); err != nil {
				return err
			}
			continue
		}
		if slot == nil || (prior != nil && compare(prior.Number, slot.Number) >= 0) {
			return fail(semreg.InvalidValue, "evse curve slots must be uniquely ordered")
		}
		if present, marked := fields["curve.slot_present"]; marked {
			if len(record) != 2 || present.Boolean == nil || *present.Boolean || !nonnegativeInteger(fields["key.series_slot"]) {
				return fail(semreg.InvalidValue, "evse grouped curve absence record")
			}
			prior = slot
			continue
		}
		for _, field := range record {
			name := strings.TrimPrefix(string(field.ID), coordinationPrefix)
			switch name {
			case "key.series_slot", "curve.duration", "curve.maximum_power", "curve.nominal_power":
				if err := (validator{}).ValidateField(definition(field.ID), field); err != nil {
					return err
				}
			default:
				return fail(semreg.InvalidValue, "evse grouped curve field")
			}
		}
		prior = slot
	}
	return nil
}

func validateCurvePeriod(record semreg.FieldRecord, fields map[string]semreg.Value) error {
	for _, field := range record {
		if field.ID != coordinationField("curve.start") && field.ID != coordinationField("curve.end") {
			return fail(semreg.InvalidValue, "evse grouped curve period field")
		}
		if err := (validator{}).ValidateField(definition(field.ID), field); err != nil {
			return err
		}
	}
	start, end := fields["curve.start"], fields["curve.end"]
	if start.Quantity != nil && end.Quantity != nil {
		return orderedInterval(start, end)
	}
	return nil
}

func curvePatchSlots(records []semreg.FieldRecord) []semreg.FieldRecord {
	if len(records) != 0 {
		if _, present := argumentField(curveSlotField, records[0]); !present {
			return records[1:]
		}
	}
	return records
}

func validateCurvePatch(records []semreg.FieldRecord) error {
	records = curvePatchSlots(records)
	if len(records) == 0 {
		return fail(semreg.InvalidValue, "evse grouped curve slots")
	}
	for _, record := range records {
		fields := coordinationValues(record)
		if fields["curve.duration"].Quantity == nil || fields["curve.maximum_power"].Quantity == nil ||
			fields["curve.nominal_power"].Quantity != nil || curveSlotAbsent(record) {
			return fail(semreg.InvalidValue, "evse grouped curve patch fields")
		}
	}
	return nil
}

func compareCurveRecords(observed, expected []semreg.FieldRecord) operation.ReadbackRelation {
	actual := make(map[semreg.Decimal]semreg.FieldRecord, len(observed))
	for _, record := range observed {
		actual[curveRecordKey(record)] = record
	}
	result := operation.ReadbackConfirms
	for _, record := range expected {
		match, found := actual[curveRecordKey(record)]
		if !found {
			return operation.ReadbackInconclusive
		}
		if curveSlotAbsent(match) != curveSlotAbsent(record) {
			return operation.ReadbackContradicts
		}
		for _, want := range record {
			got, found := argumentField(want.ID, match)
			if !found {
				return operation.ReadbackInconclusive
			}
			if !equal(got.Value, want.Value) {
				result = operation.ReadbackContradicts
			}
		}
	}
	return result
}

func curveRecordKey(record semreg.FieldRecord) semreg.Decimal {
	slot, present := argumentField(curveSlotField, record)
	if !present {
		return semreg.Decimal{}
	}
	return slot.Value.Quantity.Number
}

func withinCurveSlotCount(capability semreg.CapabilityInstance, arguments []semreg.TypedField) error {
	limit, hasLimit := argumentField(curveSlotCountMax, capability.Constraints)
	present, _ := argumentField(coordinationField("curve.slots_present"), arguments)
	if !hasLimit || !*present.Value.Boolean {
		return nil
	}
	count := 1
	if list, grouped := argumentField(curveRecordsField, arguments); grouped {
		count = len(curvePatchSlots(*list.Value.Records))
	}
	if !fitsAdvertisedCount(count, limit.Value.Quantity) {
		return fail(semreg.BoundsExceeded, "evse advertised curve slot count")
	}
	return nil
}

func fitsAdvertisedCount(count int, limit *semreg.Quantity) bool {
	return rat(limit.Number).Cmp(new(big.Rat).SetInt64(int64(count))) >= 0
}

// CurvePatchFits combines the selected series' observed and requested slots
// when the setting owner supplies its slot count constraint.
func CurvePatchFits(observed, requested semreg.Value, constraints []semreg.TypedField) bool {
	limit, hasLimit := argumentField(curveSlotCountMax, constraints)
	if !hasLimit {
		return true
	}
	if observed.Records == nil || requested.Records == nil || limit.Value.Quantity == nil {
		return false
	}
	slots := make(map[semreg.Decimal]struct{})
	for _, records := range [][]semreg.FieldRecord{*observed.Records, *requested.Records} {
		for _, record := range curvePatchSlots(records) {
			key, found := argumentField(curveSlotField, record)
			if !found || !nonnegativeInteger(key.Value) {
				return false
			}
			if curveSlotAbsent(record) {
				delete(slots, key.Value.Quantity.Number)
				continue
			}
			slots[key.Value.Quantity.Number] = struct{}{}
		}
	}
	return fitsAdvertisedCount(len(slots), limit.Value.Quantity)
}

func curveSlotAbsent(record semreg.FieldRecord) bool {
	field, _ := argumentField(coordinationField("curve.slot_present"), record)
	return field.Value.Boolean != nil && !*field.Value.Boolean
}

func validateCurveRemovals(records []semreg.FieldRecord) error {
	if len(records) == 0 {
		return fail(semreg.InvalidValue, "evse curve removal selectors")
	}
	var prior *semreg.Quantity
	for _, record := range records {
		field, found := argumentField(curveSlotField, record)
		if len(record) != 1 || !found || !nonnegativeInteger(field.Value) ||
			(prior != nil && compare(prior.Number, field.Value.Quantity.Number) >= 0) {
			return fail(semreg.InvalidValue, "evse curve removal slots must be uniquely ordered")
		}
		if err := (validator{}).ValidateField(definition(field.ID), field); err != nil {
			return err
		}
		prior = field.Value.Quantity
	}
	return nil
}

func compoundCurveExpected(patch, removals []semreg.FieldRecord) []semreg.FieldRecord {
	updates := make(map[semreg.Decimal]struct{}, len(patch))
	for _, record := range curvePatchSlots(patch) {
		updates[curveRecordKey(record)] = struct{}{}
	}
	records := append([]semreg.FieldRecord(nil), patch...)
	absent := false
	for _, record := range removals {
		if _, recreated := updates[curveRecordKey(record)]; !recreated {
			records = append(records, semreg.FieldRecord{
				{ID: coordinationField("curve.slot_present"), Value: semreg.Value{Kind: semreg.ValueBoolean, Boolean: &absent}},
				record[0],
			})
		}
	}
	slots := curvePatchSlots(records)
	sort.Slice(slots, func(i, j int) bool {
		return compare(curveRecordKey(slots[i]), curveRecordKey(slots[j])) < 0
	})
	return records
}

// CurveRemovalScopeObserved requires each requested removal to target an observed slot.
func CurveRemovalScopeObserved(observed semreg.Value, arguments []semreg.TypedField) bool {
	removals, required := argumentField(curveRemovedSlotsField, arguments)
	if !required {
		return true
	}
	if observed.Records == nil || removals.Value.Records == nil {
		return false
	}
	present := make(map[semreg.Decimal]struct{})
	for _, record := range curvePatchSlots(*observed.Records) {
		if !curveSlotAbsent(record) {
			present[curveRecordKey(record)] = struct{}{}
		}
	}
	for _, record := range *removals.Value.Records {
		if _, found := present[curveRecordKey(record)]; !found {
			return false
		}
	}
	return true
}
