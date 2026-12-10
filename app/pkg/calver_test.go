package pkg

import (
	"testing"
	"time"
)

func TestNextCalver(t *testing.T) {
	december := time.Date(2026, time.December, 10, 12, 0, 0, 0, time.UTC)
	september := time.Date(2026, time.September, 3, 0, 0, 0, 0, time.UTC)
	cases := map[string]struct {
		existingTags []string
		now          time.Time
		want         string
	}{
		"no tags":                         {nil, december, "2026.12.100"},
		"same month":                      {[]string{"latest", "2026.12.100"}, december, "2026.12.101"},
		"highest of the month, unordered": {[]string{"2026.12.103", "2026.12.100", "2026.12.101"}, december, "2026.12.104"},
		"same month, past 999":            {[]string{"2026.12.999"}, december, "2026.12.1000"},
		"earlier month":                   {[]string{"2026.11.140"}, december, "2026.12.100"},
		"same month of an earlier year":   {[]string{"2025.12.140"}, december, "2026.12.100"},
		"later month":                     {[]string{"2027.1.105"}, december, "2026.12.100"},
		"no leading zero in September":    {[]string{"2026.9.100"}, september, "2026.9.101"},
		"leading zero is foreign":         {[]string{"2026.09.100"}, september, "2026.9.100"},
		"semver":                          {[]string{"v1.3.0", "1.3.0"}, december, "2026.12.100"},
		"two parts":                       {[]string{"2026.12"}, december, "2026.12.100"},
		"counter below the start":         {[]string{"2026.12.5"}, december, "2026.12.100"},
		"no month 13":                     {[]string{"2026.13.100"}, december, "2026.12.100"},
		"month taken in UTC":              {[]string{"2026.12.100"}, time.Date(2026, time.November, 30, 23, 30, 0, 0, time.FixedZone("-02", -2*3600)), "2026.12.101"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			if got := nextCalver(c.existingTags, c.now).String(); got != c.want {
				t.Errorf("nextCalver(%q, %s) = %s, want %s", c.existingTags, c.now, got, c.want)
			}
		})
	}
}
