package vmconfig

import "testing"

func TestForCreate(t *testing.T) {
	flags := Limits{Disk: "50G"}
	got, err := flags.ForCreate([]byte(`{"vm":{"cpus":"all","disk":"30G"}}`))
	if err != nil || got != (Limits{CPUs: "all", Memory: "8G", Disk: "50G"}) {
		t.Fatalf("%+v, %v", got, err)
	}
	for _, bad := range []string{`{`, `{"vm":{"memroy":"3G"}}`, `{"vm":{"disk":20}}`, `{"vm":{"cpus":-2}}`, `{"vm":{"memory":"4294967296G"}}`} {
		if _, err := flags.ForCreate([]byte(bad)); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
}
