package graph_test

import (
	"fmt"
	"os"
	"sort"
	"strings"
	"testing"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/graph"
)

// gvConformanceFindings is the order and the wording of the document-finding
// classes in the graph conformance paragraph of README.md.
var gvConformanceFindings = []struct {
	rule  string
	label string
}{
	{gvRuleOrigin, "operator origins carry native source fields"},
	{gvRuleDecimal, "decimals are not canonical"},
	{gvRuleSnapshotID, "snapshot identifiers digest an empty retained-observation list the kernel omits"},
	{gvRuleAbbreviated, "a read snapshot's identifier is of the abbreviated object rather than the kernel snapshot"},
	{gvRuleResourceOrder, "snapshot resources are out of `resource_id` order"},
	{gvRuleSymbolObject, "a symbol value has a non-object payload"},
	{gvRuleRelationOrigin, "a kernel snapshot relation omits its required origin"},
	{gvRuleClosurePremise, "a catalog mutation expects a plane-closure refusal and breaks no closure rule"},
}

// gvCheckConformanceReport fails when the graph conformance paragraph of
// README.md does not report this run. The paragraph is the published account
// of how many vectors pass, fail and end as document findings, and of what
// the two digest assertions compare.
func gvCheckConformanceReport(t *testing.T, outcomes map[string]string, byRule map[string][]string, pinned int) {
	t.Helper()
	raw, err := os.ReadFile("../../../README.md")
	if err != nil {
		t.Fatalf("read conformance account: %v", err)
	}
	const marker = "Conformance requires every vector to pass."
	text := string(raw)
	start := strings.Index(text, marker)
	if start < 0 {
		t.Fatal("README has no graph conformance account")
	}
	section := text[start:]
	end := strings.Index(section, "\n## ")
	if end < 0 {
		t.Fatal("graph conformance account does not end before the next heading")
	}
	got := strings.Join(strings.Fields(section[:end]), " ")
	want := strings.Join(strings.Fields(gvConformanceAccount(t, outcomes, byRule, pinned)), " ")
	if got != want {
		t.Fatalf("graph conformance account = %s, want %s", got, want)
	}
}

func gvConformanceAccount(t *testing.T, outcomes map[string]string, byRule map[string][]string, pinned int) string {
	t.Helper()
	var pass, fail []string
	findings := 0
	for id, outcome := range outcomes {
		switch outcome {
		case "pass":
			pass = append(pass, id)
		case "fail":
			fail = append(fail, id)
		case "document finding":
			findings++
		default:
			t.Fatalf("vector %s has outcome %q", id, outcome)
		}
	}
	sort.Strings(pass)
	sort.Strings(fail)
	known := map[string]string{}
	for _, item := range gvConformanceFindings {
		known[item.rule] = item.label
	}
	var clauses []string
	accounted := 0
	for _, item := range gvConformanceFindings {
		n := len(byRule[item.rule])
		if n == 0 {
			continue
		}
		clauses = append(clauses, fmt.Sprintf("%s (%d)", item.label, n))
		accounted += n
	}
	if accounted != findings {
		var extra []string
		for rule, ids := range byRule {
			if _, ok := known[rule]; !ok && len(ids) != 0 {
				extra = append(extra, fmt.Sprintf("%s (%d)", rule, len(ids)))
			}
		}
		sort.Strings(extra)
		t.Fatalf("document findings %d, accounted %d, unlisted %v", findings, accounted, extra)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Conformance requires every vector to pass. The shared harness executes %d vectors and pins %d subject checks. ", len(outcomes), pinned)
	if len(pass) == 0 {
		b.WriteString("0 pass. ")
	} else {
		fmt.Fprintf(&b, "%d pass: %s. ", len(pass), gvJoinBackticks(pass))
	}
	if len(fail) == 0 {
		b.WriteString("None fail. ")
	} else {
		fmt.Fprintf(&b, "%d fail: %s. ", len(fail), gvJoinBackticks(fail))
	}
	b.WriteString("The copied document records the element-catalog digest of the seed it was written against. ")
	b.WriteString("`catalog_digest_exposed` and `digest_equals_pinned_digest` compare the loaded catalog digest with `graph.PinnedDigest`. ")
	if findings == 0 {
		b.WriteString("No vector ends as a document finding. ")
	} else {
		fmt.Fprintf(&b, "The other %d vectors end as document findings: %s. ", findings, gvJoinClauses(clauses))
	}
	b.WriteString("Each finding records the first explained refusal. Corrections can expose further disagreements in the same vector.")
	return b.String()
}

func gvJoinBackticks(ids []string) string {
	quoted := make([]string, len(ids))
	for i, id := range ids {
		quoted[i] = "`" + id + "`"
	}
	switch len(quoted) {
	case 0:
		return ""
	case 1:
		return quoted[0]
	default:
		return strings.Join(quoted[:len(quoted)-1], ", ") + " and " + quoted[len(quoted)-1]
	}
}

func gvJoinClauses(clauses []string) string {
	switch len(clauses) {
	case 0:
		return ""
	case 1:
		return clauses[0]
	default:
		return strings.Join(clauses[:len(clauses)-1], ", ") + ", and " + clauses[len(clauses)-1]
	}
}

// TestDigestAssertionsIgnoreRecordedCitation pins the comparison the
// conformance account describes. The copied document cites graph.PinnedDigest.
// Both assertions still accept the loaded catalog after that citation is
// replaced, because they compare the loaded catalog with graph.PinnedDigest
// and do not read the recorded citation.
func TestDigestAssertionsIgnoreRecordedCitation(t *testing.T) {
	doc := gvDecodeDocument(t, gvReadFixture(t))
	if err := doc.ElementCatalog.SHA256.Validate(); err != nil {
		t.Fatalf("recorded citation: %v", err)
	}
	if doc.ElementCatalog.SHA256 != graph.PinnedDigest {
		t.Fatal("recorded citation differs from graph.PinnedDigest")
	}
	doc.ElementCatalog.SHA256 = semreg.Digest("sha256:" + strings.Repeat("ab", 32))
	catalog := gvEmbedded(t)
	if catalog.Digest() != graph.PinnedDigest {
		t.Fatalf("loaded catalog digest = %s", catalog.Digest())
	}
	registry, err := semreg.NewGraphRegistry(catalog, gvAcceptedValidators()...)
	if err != nil {
		t.Fatal(err)
	}
	c := &vectorCase{t: t, doc: doc}
	if err := registryAssertions["catalog_digest_exposed"](c, registryResult{registry: registry}); err != nil {
		t.Fatalf("catalog_digest_exposed: %v", err)
	}
	if err := catalogAssertions["digest_equals_pinned_digest"](c, catalogResult{catalog: catalog}); err != nil {
		t.Fatalf("digest_equals_pinned_digest: %v", err)
	}
}
