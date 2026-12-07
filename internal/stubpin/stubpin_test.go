package stubpin

import "testing"

func TestScanFindsAuditedPins(t *testing.T) {
	for _, line := range []string{
		`want := "claude-hop host: not built yet\n"`,
		`fn stubs_are_not_implemented_until_tier_two() {}`,
		`await expect(page.locator('[data-stub="how"]')).toBeVisible()`,
		`if rec.Code != http.StatusNotImplemented {`,
	} {
		if hs := Scan(line, "stub_marker"); len(hs) != 1 {
			t.Errorf("Scan(%q) = %+v, want one stub_marker hit", line, hs)
		}
	}
}

// Test doubles are not pins: these are claude-hop base lines the first lint
// flagged.
func TestScanIgnoresTestDoubles(t *testing.T) {
	for _, line := range []string{
		`#   hop-test-dst  Debian, user max, sshd: the "homelab", with a stub ` + "`claude`",
		`cat > "$TMP/dst/claude-stub" <<'EOF'`,
		`bin      string // dir holding the stub claude`,
		`placeholder := t.TempDir()`,
	} {
		if hs := Scan(line); len(hs) != 0 {
			t.Errorf("Scan(%q) = %+v, want none", line, hs)
		}
	}
}
