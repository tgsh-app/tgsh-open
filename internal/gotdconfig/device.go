package gotdconfig

import "github.com/gotd/td/telegram"

// clientDevice describes the client in initConnection. Telegram's application
// name is associated with the selected app_id separately from these fields.
// GOOS identifies the platform without inventing an OS release or reading any
// machine-specific information. GOARCH describes the running binary's CPU target.
func clientDevice(goos, goarch, version string) telegram.DeviceConfig {
	return telegram.DeviceConfig{
		DeviceModel:    "tgsh-open (" + goarch + ")",
		SystemVersion:  goos,
		AppVersion:     version,
		SystemLangCode: "en",
		LangCode:       "en",
	}
}
