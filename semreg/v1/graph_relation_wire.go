package semreg

import "encoding/json"

type snapshotWire Snapshot
type publicationBatchWire PublicationBatch

var snapshotRelationFields = []string{"relations", "relation_absences"}
var batchRelationFields = []string{"relation_upserts", "relation_withdrawals", "absence_upserts", "absence_withdrawals"}

// MarshalJSON preserves the canonical relation representation of a historical
// snapshot when it is loaded again. Its in-memory references are normalized.
func (s Snapshot) MarshalJSON() ([]byte, error) {
	return marshalGraphRelations(snapshotWire(s), s.legacyRelationRefs, snapshotRelationFields)
}

func (s *Snapshot) UnmarshalJSON(raw []byte) error {
	var wire snapshotWire
	if err := json.Unmarshal(raw, &wire); err != nil {
		return err
	}
	if len(wire.Relations) != 0 || len(wire.RelationAbsences) != 0 {
		legacy, err := legacyGraphRelations(raw, snapshotRelationFields)
		if err != nil {
			return err
		}
		wire.legacyRelationRefs = legacy
	}
	*s = Snapshot(wire)
	return nil
}

// MarshalJSON preserves the digest preimage of a historical journal entry.
func (b PublicationBatch) MarshalJSON() ([]byte, error) {
	return marshalGraphRelations(publicationBatchWire(b), b.legacyRelationRefs, batchRelationFields)
}

func (b *PublicationBatch) UnmarshalJSON(raw []byte) error {
	var wire publicationBatchWire
	if err := json.Unmarshal(raw, &wire); err != nil {
		return err
	}
	if PublicationBatch(wire).hasRelationChanges() {
		legacy, err := legacyGraphRelations(raw, batchRelationFields)
		if err != nil {
			return err
		}
		wire.legacyRelationRefs = legacy
	}
	*b = PublicationBatch(wire)
	return nil
}

func (b PublicationBatch) hasRelationChanges() bool {
	return len(b.RelationUpserts)+len(b.RelationWithdrawals)+len(b.AbsenceUpserts)+len(b.AbsenceWithdrawals) != 0
}

func legacyGraphRelations(raw []byte, fields []string) (bool, error) {
	document, err := relationWireDocument(raw, fields)
	if err != nil {
		return false, err
	}
	var legacy, tagged bool
	for _, records := range document {
		for _, record := range records {
			var def map[string]json.RawMessage
			if err := json.Unmarshal(record["definition"], &def); err != nil {
				return false, err
			}
			legacy = legacy || def["pack"] != nil
			tagged = tagged || def["owner"] != nil
		}
	}
	if legacy && tagged {
		return false, errID(InvalidValue, "mixed historical and owner-tagged relation references")
	}
	return legacy, nil
}

func marshalGraphRelations(value any, legacy bool, fields []string) ([]byte, error) {
	raw, err := json.Marshal(value)
	if err != nil || !legacy {
		return raw, err
	}
	document, err := relationWireDocument(raw, fields)
	if err != nil {
		return nil, err
	}
	if len(document) == 0 {
		return raw, nil
	}
	var result map[string]json.RawMessage
	if err := json.Unmarshal(raw, &result); err != nil {
		return nil, err
	}
	for field, records := range document {
		for _, record := range records {
			var ref ElementRef
			if err := json.Unmarshal(record["definition"], &ref); err != nil {
				return nil, err
			}
			definition, ok := ref.DefinitionRef()
			if !ok {
				return nil, errID(InvalidValue, "historical relation owner")
			}
			refBytes, err := json.Marshal(definition)
			if err != nil {
				return nil, err
			}
			record["definition"] = refBytes
		}
		rawRecords, err := json.Marshal(records)
		if err != nil {
			return nil, err
		}
		result[field] = rawRecords
	}
	return json.Marshal(result)
}

func relationWireDocument(raw []byte, fields []string) (map[string][]map[string]json.RawMessage, error) {
	var document map[string]json.RawMessage
	if err := json.Unmarshal(raw, &document); err != nil {
		return nil, err
	}
	result := make(map[string][]map[string]json.RawMessage, len(fields))
	for _, field := range fields {
		rawRecords, ok := document[field]
		if !ok {
			continue
		}
		var records []map[string]json.RawMessage
		if err := json.Unmarshal(rawRecords, &records); err != nil {
			return nil, err
		}
		result[field] = records
	}
	return result, nil
}
