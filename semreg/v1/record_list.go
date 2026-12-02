package semreg

import "strings"

func validateRecordList(records []FieldRecord) error {
	if records == nil {
		return errID(InvalidValue, "records payload")
	}
	for _, record := range records {
		if err := validateFieldRecord(record); err != nil {
			return err
		}
	}
	return nil
}

func validateFieldRecord(record FieldRecord) error {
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
		if field.Value.Kind == ValueRecords || field.Value.Records != nil {
			return errID(InvalidValue, "nested record field")
		}
		if err := field.Validate(); err != nil {
			return err
		}
	}
	return nil
}
