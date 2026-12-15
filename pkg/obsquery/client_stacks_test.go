package obsquery

import (
	"strings"
	"testing"
	"time"
)

func stacksScope() Scope {
	end := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	return Scope{Database: LocalDatabase, Local: true, Start: end.Add(-time.Hour), End: end}
}

// Without a rekey every issue statement groups by the server fingerprint,
// byte for byte; with one, a re-keyed record's key replaces it, the server
// fingerprint staying the fallback of every other record.
func TestIssueStatementsGroupByTheRekey(t *testing.T) {
	plain, err := ServerIssues{Scope: stacksScope(), Limit: 5}.Compile()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(plain.SQL, "SELECT "+ServerFingerprintSQL+" AS fingerprint") || strings.Contains(plain.SQL, "transform(") {
		t.Fatalf("no rekey changed the grouping:\n%s", plain.SQL)
	}
	rekey := ClientRekey{ClientStackKey("shop", "412", "abc"): "0123456789abcdef"}
	for name, compile := range map[string]func() (Stmt, error){
		"list":     ServerIssues{Scope: stacksScope(), Limit: 5, Rekey: rekey}.Compile,
		"one":      ServerIssues{Scope: stacksScope(), Limit: 1, Fingerprint: "0123456789abcdef", Rekey: rekey}.Compile,
		"events":   ServerIssueEvents{Scope: stacksScope(), Limit: 1, Fingerprint: "0123456789abcdef", Rekey: rekey}.Compile,
		"versions": ServerIssueVersions{Scope: stacksScope(), Fingerprint: "0123456789abcdef", Rekey: rekey}.Compile,
		"co":       ServerIssueCoOccurring{Scope: stacksScope(), Fingerprint: "0123456789abcdef", Rekey: rekey}.Compile,
		"incident": ServerIssueIncidents{Scope: stacksScope(), Rekey: rekey}.Compile,
	} {
		st, err := compile()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !strings.Contains(st.SQL, "transform("+ClientStackKeySQL) || !strings.Contains(st.SQL, ", "+ServerFingerprintSQL+")") {
			t.Errorf("%s does not group by the rekey:\n%s", name, st.SQL)
		}
		found := false
		for _, v := range st.Params {
			if strings.Contains(v, "0123456789abcdef") && strings.HasPrefix(v, "[") {
				found = true
			}
		}
		if !found {
			t.Errorf("%s binds no rekey values: %v", name, st.Params)
		}
	}
}

// The stacks statement reads only the named apps' records that name no group
// of their own and carry a stack.
func TestClientIssueStacksCompile(t *testing.T) {
	st, err := ClientIssueStacks{Scope: stacksScope(), Services: []string{"shop"}, Limit: MaxClientStacks}.Compile()
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"GROUP BY service, build, hash", "LogAttributes['error.group'] = ''", "LogAttributes['exception.stacktrace'] != ''", "LIMIT 201", ClientBuildSQL} {
		if !strings.Contains(st.SQL, want) {
			t.Errorf("statement lacks %q:\n%s", want, st.SQL)
		}
	}
	if _, err := (ClientIssueStacks{Scope: stacksScope(), Limit: 1}).Compile(); err == nil {
		t.Error("no app was accepted")
	}
}

func TestLocalIssueIDsOfBothGroupings(t *testing.T) {
	for _, id := range []string{"sfp1-0123456789abcdef", "csfp1-0123456789abcdef"} {
		fp, err := ParseLocalIssueID(id)
		if err != nil || fp != "0123456789abcdef" || !IsLocalIssueID(id) {
			t.Errorf("ParseLocalIssueID(%s) = %q, %v", id, fp, err)
		}
	}
	if _, err := ParseLocalIssueID("cfp1-0123456789abcdef"); err == nil {
		t.Error("an unknown prefix was accepted")
	}
}
