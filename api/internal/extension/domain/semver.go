package domain

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

var semverPattern = regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-[0-9A-Za-z.-]+)?(\+[0-9A-Za-z.-]+)?$`)

type semver struct {
	major, minor, patch int
}

func parseSemVer(s string) (semver, bool) {
	m := semverPattern.FindStringSubmatch(s)
	if m == nil {
		return semver{}, false
	}
	major, err1 := strconv.Atoi(m[1])
	minor, err2 := strconv.Atoi(m[2])
	patch, err3 := strconv.Atoi(m[3])
	if err1 != nil || err2 != nil || err3 != nil {
		return semver{}, false
	}
	return semver{major: major, minor: minor, patch: patch}, true
}

// ValidSemVer 判断字符串是否为合法 SemVer（major.minor.patch[-pre][+build]）。
func ValidSemVer(s string) bool {
	_, ok := parseSemVer(s)
	return ok
}

func (v semver) compare(o semver) int {
	if v.major != o.major {
		return cmpInt(v.major, o.major)
	}
	if v.minor != o.minor {
		return cmpInt(v.minor, o.minor)
	}
	return cmpInt(v.patch, o.patch)
}

func cmpInt(a, b int) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	default:
		return 0
	}
}

type comparator struct {
	op  string
	ver semver
}

func parseRange(rng string) ([]comparator, error) {
	normalized := strings.ReplaceAll(rng, ",", " ")
	tokens := strings.Fields(normalized)
	if len(tokens) == 0 {
		return nil, fmt.Errorf("empty version range")
	}
	out := make([]comparator, 0, len(tokens))
	for _, tok := range tokens {
		op := "="
		rest := tok
		for _, cand := range []string{">=", "<=", ">", "<", "=", "^", "~"} {
			if strings.HasPrefix(tok, cand) {
				op = cand
				rest = strings.TrimPrefix(tok, cand)
				break
			}
		}
		rest = strings.TrimPrefix(rest, "v")
		v, ok := parseSemVer(rest)
		if !ok {
			return nil, fmt.Errorf("invalid version in range: %q", tok)
		}
		out = append(out, comparator{op: op, ver: v})
	}
	return out, nil
}

func (c comparator) matches(v semver) bool {
	switch c.op {
	case ">=":
		return v.compare(c.ver) >= 0
	case "<=":
		return v.compare(c.ver) <= 0
	case ">":
		return v.compare(c.ver) > 0
	case "<":
		return v.compare(c.ver) < 0
	case "=":
		return v.compare(c.ver) == 0
	case "^":
		if v.compare(c.ver) < 0 {
			return false
		}
		var upper semver
		switch {
		case c.ver.major > 0:
			upper = semver{major: c.ver.major + 1}
		case c.ver.minor > 0:
			upper = semver{minor: c.ver.minor + 1}
		default:
			upper = semver{patch: c.ver.patch + 1}
		}
		return v.compare(upper) < 0
	case "~":
		if v.compare(c.ver) < 0 {
			return false
		}
		upper := semver{major: c.ver.major, minor: c.ver.minor + 1}
		return v.compare(upper) < 0
	default:
		return false
	}
}

// SatisfiesRange 判断版本是否满足范围（空格/逗号分隔的 AND 比较器；支持 >=,<=,>,<,=,^,~）。
func SatisfiesRange(rng string, major, minor, patch int) (bool, error) {
	comps, err := parseRange(rng)
	if err != nil {
		return false, err
	}
	v := semver{major: major, minor: minor, patch: patch}
	for _, c := range comps {
		if !c.matches(v) {
			return false, nil
		}
	}
	return true, nil
}

// CheckCompatibilityRange 校验 Manifest compatibility.niceshoply：
//  1. 必须能被当前核心版本（1.0.0）满足；
//  2. 不得包含下一个主版本（2.0.0），即范围限定在 1.x 内。
func CheckCompatibilityRange(rng string) error {
	ok, err := SatisfiesRange(rng, 1, 0, 0)
	if err != nil {
		return fmt.Errorf("invalid semver range: %v", err)
	}
	if !ok {
		return fmt.Errorf("range must be satisfied by current core version %s", CurrentCoreVersion)
	}
	nextMajor, err := SatisfiesRange(rng, 2, 0, 0)
	if err != nil {
		return fmt.Errorf("invalid semver range: %v", err)
	}
	if nextMajor {
		return fmt.Errorf("range must be limited to current major version (<2.0.0)")
	}
	return nil
}

// SatisfiesCurrentCoreRange 判断 SemVer 范围表达式（如 Market 版本的 compat_range）是否被当前核心版本
// CurrentCoreVersion 满足（与更新检查候选选择规则同源）；表达式非法或不匹配返回 false。
func SatisfiesCurrentCoreRange(rng string) bool {
	v, ok := parseSemVer(CurrentCoreVersion)
	if !ok {
		return false
	}
	matched, err := SatisfiesRange(rng, v.major, v.minor, v.patch)
	return err == nil && matched
}
