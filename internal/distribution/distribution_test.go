package distribution

import "testing"

func TestIDNormalises(t *testing.T) {
	original := Distribution
	t.Cleanup(func() { Distribution = original })

	cases := map[string]string{
		"":           OSS,
		"internal":   Internal,
		" Internal ": Internal,
		"oss":        OSS,
		"OSS":        OSS,
		"unexpected": OSS,
	}
	for raw, want := range cases {
		Distribution = raw
		if got := ID(); got != want {
			t.Errorf("ID(%q) = %q, want %q", raw, got, want)
		}
	}
}

func TestIsOSS(t *testing.T) {
	original := Distribution
	t.Cleanup(func() { Distribution = original })

	Distribution = OSS
	if !IsOSS() {
		t.Fatal("oss build not reported as OSS")
	}
	Distribution = Internal
	if IsOSS() {
		t.Fatal("internal build reported as OSS")
	}
}
