package gotdconfig

import (
	"reflect"
	"runtime"
	"testing"

	"github.com/gotd/td/session"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/telegram/dcs"
	"github.com/tgsh-app/tgsh-open/internal/appversion"
)

// These are synthetic parameter checks, not native platform runs or evidence
// of how Telegram renders an authorization in Devices.
func TestClientDevicePlatforms(t *testing.T) {
	for _, tc := range []struct {
		goos, goarch, model string
	}{
		{"linux", "amd64", "tgsh-open (amd64)"},
		{"windows", "amd64", "tgsh-open (amd64)"},
		{"darwin", "arm64", "tgsh-open (arm64)"},
		{"darwin", "amd64", "tgsh-open (amd64)"},
	} {
		for _, version := range []string{"dev", "v1.2.3", "v1.2.3-rc.1", "commit-synthetic"} {
			t.Run(tc.goos+"/"+tc.goarch+"/"+version, func(t *testing.T) {
				want := telegram.DeviceConfig{
					DeviceModel: tc.model, SystemVersion: tc.goos, AppVersion: version,
					SystemLangCode: "en", LangCode: "en",
				}
				if got := clientDevice(tc.goos, tc.goarch, version); !reflect.DeepEqual(got, want) {
					t.Fatalf("device = %+v, want %+v", got, want)
				}
			})
		}
	}
}

func assertCurrentDevice(t *testing.T, got telegram.DeviceConfig) {
	t.Helper()
	want := telegram.DeviceConfig{
		DeviceModel: "tgsh-open (" + runtime.GOARCH + ")", SystemVersion: runtime.GOOS,
		AppVersion: appversion.Current(), SystemLangCode: "en", LangCode: "en",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("device = %+v, want %+v", got, want)
	}
}

func TestFileClientOptionsDevice(t *testing.T) {
	// Ambient user/machine information must have no influence on the identity.
	t.Setenv("HOSTNAME", "synthetic-private-host")
	t.Setenv("COMPUTERNAME", "synthetic-private-computer")
	t.Setenv("USER", "synthetic-private-user")
	t.Setenv("USERNAME", "synthetic-private-login")
	previous := appversion.Release
	t.Cleanup(func() { appversion.Release = previous })
	for _, release := range []string{"", "v1.2.3-rc.1"} {
		appversion.Release = release
		for _, testDC := range []bool{false, true} {
			storage := &session.StorageMemory{}
			dcResolver := &struct{ dcs.Resolver }{Resolver: telegram.TDesktopResolver()}
			settings := fileClientOptions(storage, dcResolver, testDC)
			assertCurrentDevice(t, settings.Device)
			if settings.SessionStorage != storage || settings.Resolver != dcResolver || !settings.NoUpdates {
				t.Fatal("device selection changed storage, resolver or update policy")
			}
			if testDC && !reflect.DeepEqual(settings.DCList, dcs.Test()) {
				t.Fatal("device selection changed test DCs")
			}
			if !testDC && !reflect.DeepEqual(settings.DCList, (telegram.Options{}).DCList) {
				t.Fatal("device selection changed default DCs")
			}
		}
	}
}
