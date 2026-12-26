// Package registry asks image registries which versions of an image exist.
package registry

import (
	"cmp"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// version is a tag such as "v1.27.3-alpine3.19".
type version struct {
	tag    string
	prefix string // "v" or ""
	nums   []int  // 1 27 3
	flavor string // "-alpine#.#": the suffix, its numbers left out
	extra  []int  // 3 19
}

var (
	versionTag = regexp.MustCompile(`^(v?)(\d+(?:\.\d+)*)([-+_a-zA-Z].*)?$`)
	digits     = regexp.MustCompile(`\d+`)
	commit     = regexp.MustCompile(`(?:^|[-_.+g])[0-9a-f]{7,40}(?:$|[-_.])`)
)

func parseVersion(tag string) (version, bool) {
	m := versionTag.FindStringSubmatch(tag)
	if m == nil || commit.MatchString(m[3]) {
		return version{}, false
	}
	v := version{tag: tag, prefix: m[1], flavor: digits.ReplaceAllString(m[3], "#")}
	for _, s := range strings.Split(m[2], ".") {
		n, err := strconv.Atoi(s)
		if err != nil {
			return version{}, false // too long for a number: a timestamp
		}
		v.nums = append(v.nums, n)
	}
	for _, s := range digits.FindAllString(m[3], -1) {
		n, err := strconv.Atoi(s)
		if err != nil {
			return version{}, false
		}
		v.extra = append(v.extra, n)
	}
	return v, true
}

// comparable tells whether o is another version of the same kind of tag:
// "1.27-alpine" goes with "1.28-alpine", not with "1.28", "1.28.1-alpine" or
// "1.28-rc1", and a date is not a version after 17.
func (v version) comparable(o version) bool {
	return v.prefix == o.prefix && v.flavor == o.flavor && len(v.nums) == len(o.nums) && (v.nums[0] >= 1000) == (o.nums[0] >= 1000)
}

func (v version) compare(o version) int {
	return cmp.Or(slices.Compare(v.nums, o.nums), slices.Compare(v.extra, o.extra))
}

// Precise is the image whose tag says the most about its version:
// "nginx:1.27.3" rather than "nginx:1" or "nginx:latest"; "" when there are none.
func Precise(images []string) (best string) {
	most := -1
	for _, s := range images {
		n := 0
		if v, ok := parseVersion(s[strings.LastIndex(s, ":")+1:]); ok {
			n = len(v.nums)
		}
		if n > most {
			best, most = s, n
		}
	}
	return best
}

// Newer finds the newest tag of the same kind as tag, and how many versions
// are newer. level is the first part that changes: "major", "minor", "patch"
// or, when only the suffix does, "build"; "" when tag is the newest. ok is
// false when tag is not a version.
func Newer(tag string, tags []string) (latest, level string, behind int, ok bool) {
	cur, ok := parseVersion(tag)
	if !ok {
		return "", "", 0, false
	}
	best := cur
	newer := map[string]bool{}
	for _, t := range tags {
		v, ok := parseVersion(t)
		if !ok || !cur.comparable(v) || v.compare(cur) <= 0 {
			continue
		}
		if slices.Compare(v.nums, cur.nums) > 0 {
			newer[versionTag.FindStringSubmatch(t)[2]] = true
		}
		if v.compare(best) > 0 {
			best = v
		}
	}
	if best.tag == cur.tag {
		return tag, "", 0, true
	}
	level = "build"
	for i := range cur.nums {
		if best.nums[i] != cur.nums[i] {
			level = [...]string{"major", "minor", "patch"}[min(i, 2)]
			break
		}
	}
	return best.tag, level, len(newer), true
}
