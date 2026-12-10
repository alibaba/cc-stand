package semver

import (
	"strconv"
	"strings"
)

func Compare(a, b string) (int, bool) {
	av, okA := Parse(a)
	bv, okB := Parse(b)
	if !okA || !okB {
		return 0, false
	}
	for i := 0; i < 3; i++ {
		if av.Main[i] < bv.Main[i] {
			return -1, true
		}
		if av.Main[i] > bv.Main[i] {
			return 1, true
		}
	}
	return comparePrerelease(av.Pre, bv.Pre), true
}

type Parts struct {
	Main [3]int
	Pre  []string
}

func Parse(v string) (Parts, bool) {
	v = strings.TrimSpace(strings.TrimPrefix(v, "v"))
	if i := strings.Index(v, "+"); i >= 0 {
		v = v[:i]
	}
	base, pre, hasPre := strings.Cut(v, "-")
	nums := strings.Split(base, ".")
	if len(nums) != 3 {
		return Parts{}, false
	}
	var out Parts
	for i, part := range nums {
		if part == "" {
			return Parts{}, false
		}
		n, err := strconv.Atoi(part)
		if err != nil || n < 0 {
			return Parts{}, false
		}
		out.Main[i] = n
	}
	if hasPre {
		out.Pre = strings.Split(pre, ".")
		if len(out.Pre) == 0 {
			return Parts{}, false
		}
		for _, part := range out.Pre {
			if part == "" {
				return Parts{}, false
			}
		}
	}
	return out, true
}

func comparePrerelease(a, b []string) int {
	if len(a) == 0 && len(b) == 0 {
		return 0
	}
	if len(a) == 0 {
		return 1
	}
	if len(b) == 0 {
		return -1
	}
	n := len(a)
	if len(b) < n {
		n = len(b)
	}
	for i := 0; i < n; i++ {
		cmp := comparePrereleaseIdentifier(a[i], b[i])
		if cmp != 0 {
			return cmp
		}
	}
	if len(a) < len(b) {
		return -1
	}
	if len(a) > len(b) {
		return 1
	}
	return 0
}

func comparePrereleaseIdentifier(a, b string) int {
	ai, aNum := parseNumericIdentifier(a)
	bi, bNum := parseNumericIdentifier(b)
	switch {
	case aNum && bNum:
		if ai < bi {
			return -1
		}
		if ai > bi {
			return 1
		}
		return 0
	case aNum:
		return -1
	case bNum:
		return 1
	default:
		if a < b {
			return -1
		}
		if a > b {
			return 1
		}
		return 0
	}
}

func parseNumericIdentifier(s string) (int, bool) {
	if s == "" {
		return 0, false
	}
	n, err := strconv.Atoi(s)
	return n, err == nil
}
