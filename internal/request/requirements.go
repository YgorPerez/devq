package request

// Requirements pins the app identity independently of the APK's digest.
type Requirements struct {
	HDMI                bool   `json:"hdmi,omitempty"`
	Performance         bool   `json:"performance,omitempty"`
	AcceptEmulation     bool   `json:"accept_emulation,omitempty"`
	HardwareIndependent bool   `json:"hardware_independent,omitempty"`
	Hardware            string `json:"hardware,omitempty"`
	Profile             bool   `json:"profile,omitempty"`
	Credentials         bool   `json:"credentials,omitempty"`
	Pairing             bool   `json:"pairing,omitempty"`
	Endpoint            bool   `json:"endpoint,omitempty"`
	Sound               bool   `json:"sound,omitempty"`
	Automation          bool   `json:"automation,omitempty"`
	Package             string `json:"package,omitempty"`
	Version             int64  `json:"version_code,omitempty"`
	Signer              string `json:"signer_sha256,omitempty"`
}

func (r Requirements) check(b Build, problem func(string, string, ...any)) {
	switch r.Hardware {
	case "", "phone", "tv", "firetv", "physical":
	default:
		problem("requirements.hardware", "choose physical, phone, tv or firetv")
	}
	if b.APK != "" || r.Package != "" || r.Version != 0 || r.Signer != "" {
		if !PackageName.MatchString(r.Package) {
			problem("requirements.package", "name the Android package")
		}
		if r.Version <= 0 {
			problem("requirements.version_code", "give the positive Android version code")
		}
		if !sha256Hex.MatchString(r.Signer) {
			problem("requirements.signer_sha256", "give the signing certificate SHA-256 in lower-case hex")
		}
	}
}
