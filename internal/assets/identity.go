package assets

import (
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/YgorPerez/devq/internal/proc"
	"github.com/YgorPerez/devq/internal/request"
)

var manifest = regexp.MustCompile(`(?m)^package: name='([^']+)' versionCode='([0-9]+)'`)
var certificate = regexp.MustCompile(`(?m)^Signer #[0-9]+ certificate SHA-256 digest: ([a-fA-F0-9]{64})\r?$`)

// Verify checks the selected attachment with Android SDK Build Tools. Never
// pass a relative file name as a tool option or print tool output.
func (b Build) Verify(r *request.Requirements) error {
	path, err := filepath.Abs(b.path)
	if err != nil {
		return err
	}
	run := func(name string, args ...string) ([]byte, error) {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		program := name
		// Windows SDKs ship a batch launcher. Avoid passing paths through cmd.exe.
		if name == "apksigner" {
			if launcher, err := exec.LookPath(name); err == nil && strings.EqualFold(filepath.Ext(launcher), ".bat") {
				program = "java"
				args = append([]string{"-jar", filepath.Join(filepath.Dir(launcher), "lib", "apksigner.jar")}, args...)
			}
		}
		cmd := exec.CommandContext(ctx, program, append(args, path)...)
		proc.Hide(cmd)
		out, err := cmd.Output()
		if err != nil {
			return nil, fmt.Errorf("%s failed (check Android SDK Build Tools and the APK): %w", name, err)
		}
		return out, nil
	}
	out, err := run("aapt", "dump", "badging")
	if err != nil {
		return err
	}
	m := manifest.FindSubmatch(out)
	if m == nil {
		return fmt.Errorf("cannot read package and version_code from APK manifest")
	}
	version, err := strconv.ParseInt(string(m[2]), 10, 64)
	if err != nil || version <= 0 || !request.PackageName.Match(m[1]) {
		return fmt.Errorf("invalid package or version_code in APK manifest")
	}
	if r.Package != "" && string(m[1]) != r.Package {
		return fmt.Errorf("requirements.package does not match the attached APK")
	}
	if r.Version != 0 && version != r.Version {
		return fmt.Errorf("requirements.version_code does not match APK version_code %s", m[2])
	}
	out, err = run("apksigner", "verify", "--print-certs")
	if err != nil {
		return fmt.Errorf("APK signature: %w", err)
	}
	certs := certificate.FindAllSubmatch(out, -1)
	if len(certs) != 1 || r.Signer != "" && !strings.EqualFold(string(certs[0][1]), r.Signer) {
		return fmt.Errorf("APK signature: expected one signer matching requirements.signer_sha256")
	}
	r.Package, r.Version, r.Signer = string(m[1]), version, strings.ToLower(string(certs[0][1]))
	return nil
}
