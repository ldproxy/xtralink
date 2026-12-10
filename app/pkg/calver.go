package pkg

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// calver is the version autoTag releases under: <year>.<month>.<counter>.
// The month has no leading zero because semver forbids leading zeros in
// numeric parts, and the versions must stay valid semver.
type calver struct{ year, month, counter int }

const firstCounter = 100

func (v calver) String() string {
	return fmt.Sprintf("%d.%d.%d", v.year, v.month, v.counter)
}

// parseCalver accepts only exactly what String writes, so a tag like
// "2026.09.100" or "2026.12.5" is not taken for one of ours.
func parseCalver(tag string) (calver, bool) {
	parts := strings.Split(tag, ".")
	if len(parts) != 3 {
		return calver{}, false
	}
	var numbers [3]int
	for i, part := range parts {
		n, err := strconv.Atoi(part)
		if err != nil {
			return calver{}, false
		}
		numbers[i] = n
	}
	v := calver{year: numbers[0], month: numbers[1], counter: numbers[2]}
	isOfTheScheme := v.month >= 1 && v.month <= 12 && v.counter >= firstCounter && v.String() == tag
	return v, isOfTheScheme
}

// nextCalver counts on from the highest release of the current UTC month
// among the existing tags, not from latest: latest may have been moved back
// to an older release, and counting from it would hit a tag that exists.
func nextCalver(existingTags []string, now time.Time) calver {
	now = now.UTC()
	next := calver{year: now.Year(), month: int(now.Month()), counter: firstCounter}
	for _, tag := range existingTags {
		release, ok := parseCalver(tag)
		if ok && release.year == next.year && release.month == next.month && release.counter >= next.counter {
			next.counter = release.counter + 1
		}
	}
	return next
}
