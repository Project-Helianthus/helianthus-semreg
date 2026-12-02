package evse

import (
	"sort"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
)

func parseTariffBoundaries(records []semreg.FieldRecord) (map[semreg.Decimal]tariffBoundary, error) {
	boundaries := make(map[semreg.Decimal]tariffBoundary, len(records))
	allowed := []string{"key.boundary", "tariff.lower_power", "tariff.upper_power", "tariff.lower_energy", "tariff.upper_energy", "tariff.lower_count", "tariff.upper_count"}
	for _, record := range records {
		fields, err := selectedRecordFields(record, allowed...)
		if err != nil {
			return nil, err
		}
		id, err := tariffMemberID(fields["key.boundary"], len(records))
		if err != nil {
			return nil, err
		}
		if _, present := boundaries[id]; present {
			return nil, fail(semreg.DuplicateKey, "evse tariff boundary")
		}
		boundary, err := parseTariffBoundary(fields)
		if err != nil {
			return nil, err
		}
		boundaries[id] = boundary
	}
	return boundaries, nil
}

func parseTariffBoundary(fields map[string]semreg.Value) (tariffBoundary, error) {
	var boundary tariffBoundary
	for _, kind := range []string{"power", "energy", "count"} {
		lower, upper := fields["tariff.lower_"+kind].Quantity, fields["tariff.upper_"+kind].Quantity
		if lower == nil && upper == nil {
			continue
		}
		if boundary.kind != "" {
			return tariffBoundary{}, fail(semreg.InvalidValue, "evse mixed tariff boundary kinds")
		}
		boundary = tariffBoundary{kind: kind, lower: lower, upper: upper}
	}
	if boundary.kind == "" {
		return tariffBoundary{}, fail(semreg.InvalidValue, "evse ambiguous tariff boundary kind")
	}
	return boundary, nil
}

type tierBoundary struct {
	tier     semreg.Decimal
	boundary tariffBoundary
}

func resolveTariffBoundaries(tiers map[semreg.Decimal]tariffTier) error {
	byIdentity := make(map[semreg.Decimal][]tierBoundary)
	for tierID, tier := range tiers {
		for boundaryID, boundary := range tier.boundaries {
			byIdentity[boundaryID] = append(byIdentity[boundaryID], tierBoundary{tierID, boundary})
		}
	}
	for id, entries := range byIdentity {
		if err := resolveBoundaryIdentity(entries); err != nil {
			return err
		}
		for _, entry := range entries {
			tiers[entry.tier].boundaries[id] = entry.boundary
		}
	}
	return nil
}

func resolveBoundaryIdentity(entries []tierBoundary) error {
	for _, entry := range entries {
		if entry.boundary.kind != entries[0].boundary.kind {
			return fail(semreg.InvalidValue, "evse tariff boundary identity changes kind")
		}
	}
	sort.Slice(entries, func(i, j int) bool {
		a, b := entries[i].boundary, entries[j].boundary
		left, right := a.lower, b.lower
		if left == nil {
			left = a.upper
		}
		if right == nil {
			right = b.upper
		}
		order := compare(left.Number, right.Number)
		if order == 0 {
			return a.lower == nil && b.lower != nil
		}
		return order < 0
	})
	for i := range entries {
		boundary := &entries[i].boundary
		if boundary.lower == nil && i > 0 {
			boundary.lower = entries[i-1].boundary.upper
			if boundary.lower == nil {
				return fail(semreg.InvalidValue, "evse unresolved tariff lower boundary")
			}
		}
		if boundary.upper == nil && i+1 < len(entries) {
			boundary.upper = entries[i+1].boundary.lower
			if boundary.upper == nil {
				return fail(semreg.InvalidValue, "evse unresolved tariff upper boundary")
			}
		}
		if boundary.lower != nil && boundary.upper != nil && compare(boundary.lower.Number, boundary.upper.Number) >= 0 {
			return fail(semreg.InvalidValue, "evse reversed tariff boundaries")
		}
		if i > 0 && compare(entries[i-1].boundary.upper.Number, boundary.lower.Number) > 0 {
			return fail(semreg.InvalidValue, "evse overlapping tariff boundaries")
		}
	}
	return nil
}
