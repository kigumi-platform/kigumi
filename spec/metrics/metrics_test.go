package metrics

import (
	"os"
	"strings"
	"testing"
)

func TestCheckPrefix(t *testing.T) {
	for p, ok := range map[string]bool{
		"workflow_dagu": true, "workflows": true, "notify_email": true, "controllers": true, "gopher": true, "catalog": true,
		"workflow": false, "http": false, "http_client": false, "go": false, "kigumi": false, "kigumi_x": false, "scrape": false,
		"": false, "Work": false, "a__b": false, "a_": false, "workflow-dagu": false,
	} {
		if got := CheckPrefix(p) == nil; got != ok {
			t.Errorf("CheckPrefix(%q) ok %v, want %v", p, got, ok)
		}
	}
}

func TestAllowed(t *testing.T) {
	for _, c := range []struct {
		prefix, name, why string
	}{
		{"workflow_dagu", "workflow_dagu_gate_answers_total", ""},
		{"workflow_dagu", "workflow_runs_started_total", ""},
		{"workflow_dagu", "http_client_request_duration_seconds", ""},
		{"workflow_dagu", "catalog_entities", NotOwn},
		{"workflow_dagu", "workflow_daguish_total", NotOwn},
		{"workflow_dagu", "kigumi_requests_total", NotReserved},
		{"workflow_dagu", "go_goroutines", NotReserved},
		{"go", "go_goroutines", NotReserved},
		{"workflow", "workflow_foo_total", NotOwn}, // a refused prefix serves only the shared families
		{"workflow", "workflow_runs_active", ""},
	} {
		ok, why := Allowed(c.prefix, c.name)
		if ok != (c.why == "") || why != c.why {
			t.Errorf("Allowed(%q, %q) = %v %q, want %q", c.prefix, c.name, ok, why, c.why)
		}
	}
}

func TestPrefix(t *testing.T) {
	if got := Prefix("workflow-dagu", ""); got != "workflow_dagu" {
		t.Errorf("got %q", got)
	}
	if got := Prefix("billing-2", "workflow_dagu"); got != "workflow_dagu" {
		t.Errorf("got %q", got)
	}
}

// TestInProtocol: the plugin protocol's GET /_kigumi/metrics and the plugin
// guide name every shared and reserved family, as plugins not written in
// Go read them there.
func TestInProtocol(t *testing.T) {
	for _, file := range []string{"../plugin/openapi.yml", "../../docs/plugin-development.md"} {
		b, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		doc := strings.Join(strings.Fields(string(b)), " ")
		for _, fs := range [][]Family{Shared, Reserved} {
			for _, f := range fs {
				if !strings.Contains(doc, " "+f.Prefix+",") && !strings.Contains(doc, " "+f.Prefix+" ") && !strings.Contains(doc, " "+f.Prefix+".") && !strings.Contains(doc, "`"+f.Prefix+"`") {
					t.Errorf("%s does not name the family %s", file, f.Prefix)
				}
			}
		}
	}
}
