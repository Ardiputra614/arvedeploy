package runtime

import "testing"

func TestProcessEnvExpandsPort(t *testing.T) {
	got := processEnv([]string{"LEADGEN_ADDR=127.0.0.1:${PORT}", "OTHER=$PORT"}, "/r", 31234)
	want := map[string]bool{"PORT=31234": true, "LEADGEN_ADDR=127.0.0.1:31234": true, "OTHER=$PORT": true}
	n := 0
	for _, kv := range got {
		if want[kv] {
			n++
		}
	}
	if n != 3 {
		t.Fatalf("got %v", got)
	}
}
