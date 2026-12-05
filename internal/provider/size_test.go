package provider

import "testing"

func TestSize(t *testing.T) {
	for in, want := range map[string]int64{"0": 0, "512": 512, "1K": 1 << 10, "256M": 256 << 20, "262144K": 256 << 20, "2G": 2 << 30} {
		if got, ok := parseSize(in); !ok || got != want {
			t.Errorf("parseSize(%q) = %d, %t; want %d", in, got, ok, want)
		}
	}
	// The largest sizes that fit are accepted, and one more does not wrap around.
	if got, ok := parseSize("8191P"); !ok || got != 8191<<50 {
		t.Errorf("parseSize(8191P) = %d, %t", got, ok)
	}
	for _, in := range []string{"", "1.5G", "1g", "M", "-1", "8192P", "17179869188G", "9223372036854775808", "99999999999999999999K"} {
		if _, ok := parseSize(in); ok {
			t.Errorf("parseSize(%q) accepted", in)
		}
	}
	for in, want := range map[int64]string{0: "0", 1000: "1000", 1 << 10: "1K", 1536 << 20: "1536M", 1 << 30: "1G"} {
		if got := formatSize(in); got != want {
			t.Errorf("formatSize(%d) = %q, want %q", in, got, want)
		}
	}
}

func TestSamePlatform(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{
		{"linux/arm64", "linux/arm64/v8", true},
		{"linux/arm64/v8", "linux/arm64/v8", true},
		{"linux/arm64/v7", "linux/arm64/v8", false},
		{"linux/amd64", "linux/arm64", false},
		{"", "", true},
		{"", "linux/arm64", false},
		{"linux", "linux/arm64", false},
	} {
		if got := samePlatform(c.a, c.b); got != c.want {
			t.Errorf("samePlatform(%q, %q) = %t, want %t", c.a, c.b, got, c.want)
		}
	}
}
