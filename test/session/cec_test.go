package session

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/YgorPerez/devq/internal/devqtest"
)

const cecSetting = "settings/global/hdmi_control_enabled"

func secondStick(t *testing.T) (*devqtest.Device, *devqtest.Machine) {
	t.Helper()
	w := devqtest.New(t)
	d := w.DeviceAt("10.123.45.79:5555")
	d.Says("OTHERSTICK", "AFTMM")
	win := w.Machine("WIN")
	if err := os.MkdirAll(win.Home(), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(win.Home(), "devices.json"), []byte(`{"firestick2":{"ip":"10.123.45.79","serial":"OTHERSTICK","model":"AFTMM"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	return d, win
}

func TestSecondStickCannotClaimTheTCLInputDuringTests(t *testing.T) {
	for _, initial := range []string{"1", "0", ""} {
		t.Run("initial="+initial, func(t *testing.T) {
			t.Parallel()
			d, win := secondStick(t)
			d.Set(cecSetting, initial)
			opened(t, win, `device="firestick2"`)
			if d.Get(cecSetting) != "0" {
				t.Error("CEC still enabled when the keeper can wake the stick")
			}
			win.OK("session", "close", "firestick2")
			if got := d.Get(cecSetting); got != initial {
				t.Errorf("restored %q, want %q", got, initial)
			}
		})
	}
}

func TestStickRefusesToOpenIfCECStaysOn(t *testing.T) {
	t.Parallel()
	d, win := secondStick(t)
	d.Set(cecSetting, "1")
	d.Set("hdmi", "enabled")
	id := claimed(t, win, `device="firestick2"`)
	r := win.Run("session", "open", id)
	if r.Code == 0 || !strings.Contains(r.Stderr, "CEC") {
		t.Fatalf("expected HDMI-CEC failure, got %v", r)
	}
	d.Until("CEC restored", func() bool { return d.Get(cecSetting) == "1" })
}

func TestStickRestoresCECWhenItsHolderDies(t *testing.T) {
	t.Parallel()
	d, win := secondStick(t)
	d.Set(cecSetting, "1")
	opened(t, win, `device="firestick2"`)
	if d.Get(cecSetting) != "0" {
		t.Fatal("CEC still enabled")
	}
	pid := int(object(t, win.OK("session", "status", "firestick2"))["pid"].(float64))
	holder, err := os.FindProcess(pid)
	if err != nil {
		t.Fatal(err)
	}
	if err := holder.Kill(); err != nil {
		t.Fatal(err)
	}
	d.Until("CEC restored", func() bool { return d.Get(cecSetting) == "1" })
}
