package semreg

import "strings"

const maxRecordListDepth = 3

func validateRecordList(records []FieldRecord, depth int) error {
	if depth > maxRecordListDepth {
		return errID(BoundsExceeded, "record nesting")
	}
	if records == nil {
		return errID(InvalidValue, "records payload")
	}
	for _, record := range records {
		if err := validateFieldRecord(record, depth); err != nil {
			return err
		}
	}
	return nil
}

func validateFieldRecord(record FieldRecord, depth int) error {
	if len(record) < 1 || len(record) > 64 {
		return errID(BoundsExceeded, "record fields")
	}
	duplicates, ordered := duplicateAndOrder(record, func(a, b TypedField) int {
		return strings.Compare(string(a.ID), string(b.ID))
	})
	if duplicates {
		return errID(DuplicateKey, "record fields")
	}
	if !ordered {
		return errID(NoncanonicalOrder, "record fields")
	}
	for _, field := range record {
		if err := bestError(field.ID.Validate(), field.Value.validate(depth)); err != nil {
			return err
		}
	}
	return nil
}
