package spec

import (
	"fmt"
	"strings"
	"time"
	_ "time/tzdata" // zones work where the system has no tzdata, such as distroless images
)

// CheckTimezone reports whether name is an IANA time zone kigumi takes, such
// as Europe/Berlin or UTC: config's timezone, a User's or Group's
// spec.profile.timezone, a person's preference. A zone name, never a fixed
// offset such as +09:00, so daylight saving time follows the zone's rules;
// never Local, which means whatever the machine is set to.
func CheckTimezone(name string) error {
	if name == "" || name == "Local" || strings.ContainsAny(name, " \t") || strings.HasPrefix(name, "+") || strings.HasPrefix(name, "-") {
		return fmt.Errorf("%q is not an IANA time zone, such as Europe/Berlin or UTC", name)
	}
	if _, err := time.LoadLocation(name); err != nil {
		return fmt.Errorf("%q is not an IANA time zone, such as Europe/Berlin or UTC", name)
	}
	return nil
}
