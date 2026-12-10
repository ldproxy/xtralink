package pkg

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// calver is the version autoTag releases under: <year>.<month>.<counter>,
// valid semver, so the month has no leading zero.
type calver struct{ year, month, counter int }

// firstCounter is the counter of the first release of every month.
const firstCounter = 100

func (v calver) String() string {
	return fmt.Sprintf("%d.%d.%d", v.year, v.month, v.counter)
}

// parseCalver accepts only what String writes for a version of the
// scheme: no leading zeros, a real month, a counter from firstCounter.
func parseCalver(version string) (calver, bool) {
	parts := strings.Split(version, ".")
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
	isOfTheScheme := v.month >= 1 && v.month <= 12 && v.counter >= firstCounter && v.String() == version
	return v, isOfTheScheme
}

// nextCalver is the version to release at now, given the version of the
// release on latest: the next counter in the same UTC month, else the
// first of this month.
func nextCalver(onLatest string, now time.Time) calver {
	now = now.UTC()
	next := calver{year: now.Year(), month: int(now.Month()), counter: firstCounter}
	if latest, ok := parseCalver(onLatest); ok && latest.year == next.year && latest.month == next.month {
		next.counter = latest.counter + 1
	}
	return next
}
