package semreg

import (
	"math/big"
	"reflect"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

// The errors below identify validation and admission failures on the wire.
const (
	InvalidJSON                    ErrorID = "invalid_json"
	DuplicateKey                   ErrorID = "duplicate_key"
	InvalidContract                ErrorID = "invalid_contract"
	MissingMember                  ErrorID = "missing_member"
	UnknownMember                  ErrorID = "unknown_member"
	InvalidIdentifier              ErrorID = "invalid_identifier"
	InvalidDecimal                 ErrorID = "invalid_decimal"
	InvalidValue                   ErrorID = "invalid_value"
	InvalidTime                    ErrorID = "invalid_time"
	InvalidEvidence                ErrorID = "invalid_evidence"
	InvalidEnum                    ErrorID = "invalid_enum"
	BoundsExceeded                 ErrorID = "bounds_exceeded"
	NoncanonicalOrder              ErrorID = "noncanonical_order"
	DigestMismatch                 ErrorID = "digest_mismatch"
	DanglingReference              ErrorID = "dangling_reference"
	DerivationCycle                ErrorID = "derivation_cycle"
	StaleSourceEpoch               ErrorID = "stale_source_epoch"
	StaleDriverGeneration          ErrorID = "stale_driver_generation"
	SequenceConflict               ErrorID = "sequence_conflict"
	RevisionConflict               ErrorID = "revision_conflict"
	IncomparableClockEpoch         ErrorID = "incomparable_clock_epoch"
	GenerationTransitionIncomplete ErrorID = "generation_transition_incomplete"
	DefinitionOwnerConflict        ErrorID = "definition_owner_conflict"
	DefinitionOwnerMissing         ErrorID = "definition_owner_missing"
	IdentityNotQualified           ErrorID = "identity_not_qualified"
	CapabilityNotQualified         ErrorID = "capability_not_qualified"
	CapabilityUnavailable          ErrorID = "capability_unavailable"
	AuthorityMissing               ErrorID = "authority_missing"
	DeadlineExpired                ErrorID = "deadline_expired"
	PreconditionFailed             ErrorID = "precondition_failed"
	RouteSelectionForbidden        ErrorID = "route_selection_forbidden"
	AmbiguousRoute                 ErrorID = "ambiguous_route"
	RetryForbidden                 ErrorID = "retry_forbidden"
	InvalidOutcome                 ErrorID = "invalid_outcome"
	EchoSuppressed                 ErrorID = "echo_suppressed"
	CausalBudgetExceeded           ErrorID = "causal_budget_exceeded"
	ProjectionIncomplete           ErrorID = "projection_incomplete"
	AliasNotRoutable               ErrorID = "alias_not_routable"
)

// Stable errors of the semantic resource graph. They extend the v1 list and
// take their places in the error precedence below.
const (
	StaleRelation        ErrorID = "stale_relation"
	MembershipMissing    ErrorID = "membership_missing"
	DuplicateIdentity    ErrorID = "duplicate_identity"
	IdentityDrift        ErrorID = "identity_drift"
	RelationNotQualified ErrorID = "relation_not_qualified"
)

// Error carries a stable validation reason and optional diagnostic detail.
type Error struct {
	ID     ErrorID
	Detail string
}

// Error returns the reason followed by any diagnostic detail.
func (e *Error) Error() string {
	if e.Detail == "" {
		return string(e.ID)
	}
	return string(e.ID) + ": " + e.Detail
}
func errID(id ErrorID, detail string) error { return &Error{ID: id, Detail: detail} }

// ErrorIdentifier returns the ID of an unwrapped kernel error or InvalidValue otherwise.
func ErrorIdentifier(err error) ErrorID {
	if e, ok := err.(*Error); ok {
		return e.ID
	}
	return InvalidValue
}

var errorRanks = map[ErrorID]int{
	InvalidJSON: 1, DuplicateKey: 2, InvalidContract: 3, MissingMember: 4, UnknownMember: 5,
	InvalidIdentifier: 6, InvalidDecimal: 7, InvalidValue: 8, InvalidTime: 9, InvalidEvidence: 10,
	InvalidEnum: 11, BoundsExceeded: 12, NoncanonicalOrder: 13, DigestMismatch: 14,
	DanglingReference: 15, DerivationCycle: 16, StaleSourceEpoch: 17, StaleDriverGeneration: 18,
	StaleRelation: 19, SequenceConflict: 20, RevisionConflict: 21, IncomparableClockEpoch: 22,
	GenerationTransitionIncomplete: 23, DefinitionOwnerConflict: 24, DefinitionOwnerMissing: 25,
	MembershipMissing: 26, IdentityNotQualified: 27, DuplicateIdentity: 28, IdentityDrift: 29,
	RelationNotQualified: 30, CapabilityNotQualified: 31, CapabilityUnavailable: 32,
	AuthorityMissing: 33, DeadlineExpired: 34, PreconditionFailed: 35,
	RouteSelectionForbidden: 36, AmbiguousRoute: 37, RetryForbidden: 38, InvalidOutcome: 39,
	EchoSuppressed: 40, CausalBudgetExceeded: 41, ProjectionIncomplete: 42, AliasNotRoutable: 43,
}

func bestError(errors ...error) error {
	var best error
	bestRank := int(^uint(0) >> 1)
	for _, candidate := range errors {
		if candidate == nil {
			continue
		}
		rank, ok := errorRanks[ErrorIdentifier(candidate)]
		if !ok {
			rank = errorRanks[InvalidValue]
		}
		if rank < bestRank {
			best, bestRank = candidate, rank
		}
	}
	return best
}

var (
	contractRE    = regexp.MustCompile(`^[a-z][a-z0-9]*(?:[._/-][a-z0-9]+)*(?:[./]v[1-9][0-9]*)$`)
	definitionRE  = regexp.MustCompile(`^[a-z][a-z0-9]*(?:[._-][a-z0-9]+)+$`)
	opaqueRE      = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/@-]*$`)
	semverRE      = regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`)
	digestRE      = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	errorIDRE     = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)
	coefficientRE = regexp.MustCompile(`^(0|-?[1-9][0-9]*)$`)
	u64RE         = regexp.MustCompile(`^(0|[1-9][0-9]*)$`)
	i64RE         = regexp.MustCompile(`^(0|-?[1-9][0-9]*)$`)
)

func validDefinition(v DefinitionID) bool {
	return len(v) >= 3 && len(v) <= 160 && definitionRE.MatchString(string(v))
}
func validContract(v ContractVersion) bool {
	return len(v) >= 1 && len(v) <= 128 && contractRE.MatchString(string(v))
}
func validOpaque(v string) bool          { return len(v) >= 1 && len(v) <= 256 && opaqueRE.MatchString(v) }
func validSemver(v SemanticVersion) bool { return semverRE.MatchString(string(v)) }
func validVersionLabel(v VersionLabel) bool {
	s := string(v)
	if len(s) < 1 || len(s) > 128 || strings.TrimSpace(s) != s {
		return false
	}
	for _, r := range s {
		if r > unicode.MaxASCII || unicode.IsControl(r) {
			return false
		}
	}
	return true
}
func u64(v Uint64) (*big.Int, bool) {
	if !u64RE.MatchString(string(v)) {
		return nil, false
	}
	n, ok := new(big.Int).SetString(string(v), 10)
	return n, ok && n.Sign() >= 0 && n.BitLen() <= 64
}
func i64(v Int64) (*big.Int, bool) {
	if !i64RE.MatchString(string(v)) {
		return nil, false
	}
	n, ok := new(big.Int).SetString(string(v), 10)
	return n, ok && n.IsInt64()
}
func positive(v Uint64) bool { n, ok := u64(v); return ok && n.Sign() > 0 }
func compareSemver(a, b SemanticVersion) (int, bool) {
	if !validSemver(a) || !validSemver(b) {
		return 0, false
	}
	ap, bp := strings.Split(string(a), "."), strings.Split(string(b), ".")
	for i := range ap {
		an, _ := new(big.Int).SetString(ap[i], 10)
		bn, _ := new(big.Int).SetString(bp[i], 10)
		if cmp := an.Cmp(bn); cmp != 0 {
			return cmp, true
		}
	}
	return 0, true
}
func compareUint64(a, b Uint64) int {
	an, _ := u64(a)
	bn, _ := u64(b)
	if an == nil || bn == nil {
		return strings.Compare(string(a), string(b))
	}
	return an.Cmp(bn)
}
func validateText(s string, min, max int, controls bool) error {
	if !utf8.ValidString(s) || !norm.NFC.IsNormalString(s) {
		return errID(InvalidValue, "text")
	}
	if len(s) < min || len(s) > max {
		return errID(BoundsExceeded, "text")
	}
	for _, r := range s {
		if unicode.IsControl(r) && (!controls || (r != '\t' && r != '\n' && r != '\r')) {
			return errID(InvalidValue, "text control")
		}
	}
	return nil
}
func duplicateAndOrder[T any](items []T, compare func(T, T) int) (bool, bool) {
	// Invalid keys do not acquire an identity through their Go zero value.
	seen := make(map[string]struct{})
	var previous T
	havePrevious, duplicate, ordered := false, false, true
	for _, item := range items {
		if collectionKeyValid(reflect.ValueOf(item)) {
			key := collectionKey(reflect.ValueOf(item))
			if _, exists := seen[key]; exists {
				duplicate = true
			}
			seen[key] = struct{}{}
			if havePrevious && compare(previous, item) > 0 {
				ordered = false
			}
			previous, havePrevious = item, true
		}
	}
	return duplicate, ordered
}

// Record validates the invariants that can be checked without a publication context.
type Record interface{ Validate() error }

// ContractDiscriminator identifies the required contract-bearing member for a
// public document implemented by a versioned child package. It lets Decode
// retain its strict, pre-binding discriminator validation without creating an
// import from the protocol-neutral root package to a child package.
type ContractDiscriminator interface {
	ContractDiscriminator() (member string, expected ContractVersion)
}

// WireFixedContract declares a required child-package member whose supplied
// value must equal an exact contract version. Unlike ContractDiscriminator,
// absence remains the ordinary MissingMember error for a nested record.
type WireFixedContract interface {
	WireFixedContract() (member string, expected ContractVersion)
}

// WireCollectionIdentity declares the independently knowable key fields of a
// child-package collection element. Decode uses it only when another member
// prevents whole-record binding, so malformed non-key siblings cannot suppress
// duplicate or ordering diagnostics for an otherwise complete key.
//
// Implementations must validate only the returned key fields. They must not
// derive an identity from malformed key data or inspect non-key payload.
type WireCollectionIdentity interface {
	WireCollectionKeyFields() []string
	ValidateWireCollectionKey() error
}

// Validate checks the contract identifier and its version suffix.
func (v ContractVersion) Validate() error {
	if !validContract(v) {
		return errID(InvalidContract, "contract")
	}
	return nil
}

// Validate checks the dot-separated definition identifier syntax.
func (v DefinitionID) Validate() error {
	if !validDefinition(v) {
		return errID(InvalidIdentifier, "definition")
	}
	return nil
}

// Validate checks the wire syntax of an opaque identifier.
func (v OpaqueID) Validate() error {
	if !validOpaque(string(v)) {
		return errID(InvalidIdentifier, "opaque id")
	}
	return nil
}

// Validate checks the hash algorithm prefix and hexadecimal digest syntax.
func (v Digest) Validate() error {
	if !digestRE.MatchString(string(v)) {
		return errID(InvalidValue, "digest")
	}
	return nil
}

// Validate requires a registered error identifier.
func (v ErrorID) Validate() error {
	if !errorIDRE.MatchString(string(v)) {
		return errID(InvalidValue, "error id")
	}
	if _, ok := errorRanks[v]; !ok {
		return errID(InvalidValue, "error id")
	}
	return nil
}

// Validate requires a canonical semantic version.
func (v SemanticVersion) Validate() error {
	if !validSemver(v) {
		return errID(InvalidIdentifier, "semantic version")
	}
	return nil
}

// Validate checks the wire syntax of a native version label.
func (v VersionLabel) Validate() error {
	if !validVersionLabel(v) {
		return errID(InvalidValue, "version label")
	}
	return nil
}

// Validate checks the canonical decimal string and unsigned 64-bit bounds.
func (v Uint64) Validate() error {
	if _, ok := u64(v); !ok {
		return errID(InvalidValue, "uint64")
	}
	return nil
}

// Validate checks the canonical decimal string and signed 64-bit bounds.
func (v Int64) Validate() error {
	if _, ok := i64(v); !ok {
		return errID(InvalidValue, "int64")
	}
	return nil
}

// Validate requires ordered canonical endpoints.
func (r VersionRange) Validate() error {
	cmp, ok := compareSemver(r.Minimum, r.MaximumExclusive)
	var syntax error
	if !validSemver(r.Minimum) || !validSemver(r.MaximumExclusive) {
		syntax = errID(InvalidIdentifier, "version range")
	}
	var order error
	if ok && cmp >= 0 {
		order = errID(InvalidValue, "version range")
	}
	return bestError(syntax, order)
}

// Matches reports whether v is at least Minimum and below MaximumExclusive.
func (r VersionRange) Matches(v SemanticVersion) (bool, error) {
	if err := bestError(r.Validate(), v.Validate()); err != nil {
		return false, err
	}
	low, _ := compareSemver(r.Minimum, v)
	high, _ := compareSemver(v, r.MaximumExclusive)
	return low <= 0 && high < 0, nil
}

func validateOpaqueValue(v string, detail string) error {
	if !validOpaque(v) {
		return errID(InvalidIdentifier, detail)
	}
	return nil
}

// Validate checks the wire syntax of the asset identifier.
func (v AssetID) Validate() error { return validateOpaqueValue(string(v), "asset id") }

// Validate checks the wire syntax of the source identifier.
func (v SourceID) Validate() error { return validateOpaqueValue(string(v), "source id") }

// Validate checks the wire syntax of the source epoch identifier.
func (v SourceEpochID) Validate() error { return validateOpaqueValue(string(v), "source epoch id") }

// Validate checks the wire syntax of the clock epoch identifier.
func (v ClockEpochID) Validate() error { return validateOpaqueValue(string(v), "clock epoch id") }

// Validate checks the wire syntax of the native binding identifier.
func (v NativeBindingID) Validate() error { return validateOpaqueValue(string(v), "binding id") }

// Validate checks the wire syntax of the candidate identifier.
func (v CandidateID) Validate() error { return validateOpaqueValue(string(v), "candidate id") }

// Validate checks the wire syntax of the conflict identifier.
func (v ConflictID) Validate() error { return validateOpaqueValue(string(v), "conflict id") }

// Validate checks the wire syntax of the capability instance identifier.
func (v CapabilityInstanceID) Validate() error {
	return validateOpaqueValue(string(v), "capability instance id")
}

// Validate checks the wire syntax of the service instance identifier.
func (v ServiceInstanceID) Validate() error {
	return validateOpaqueValue(string(v), "service instance id")
}

// Validate checks the wire syntax of the snapshot identifier.
func (v SnapshotID) Validate() error { return validateOpaqueValue(string(v), "snapshot id") }

// Validate checks the wire syntax of the batch identifier.
func (v BatchID) Validate() error { return validateOpaqueValue(string(v), "batch id") }

// Validate checks the wire syntax of the intent identifier.
func (v IntentID) Validate() error { return validateOpaqueValue(string(v), "intent id") }

// Validate checks the wire syntax of the attempt identifier.
func (v AttemptID) Validate() error { return validateOpaqueValue(string(v), "attempt id") }

// Validate checks the wire syntax of the origin identifier.
func (v OriginID) Validate() error { return validateOpaqueValue(string(v), "origin id") }

// Validate checks the wire syntax of the correlation identifier.
func (v CorrelationID) Validate() error { return validateOpaqueValue(string(v), "correlation id") }

// Validate checks the wire syntax of the idempotency key.
func (v IdempotencyKey) Validate() error { return validateOpaqueValue(string(v), "idempotency key") }

// Validate checks the wire syntax of the policy identifier.
func (v PolicyID) Validate() error { return validateOpaqueValue(string(v), "policy id") }

// Validate checks the wire syntax of the target identifier.
func (v TargetID) Validate() error { return validateOpaqueValue(string(v), "target id") }
