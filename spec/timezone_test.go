package spec

import "testing"

func TestCheckTimezone(t *testing.T) {
	for _, ok := range []string{"UTC", "Europe/Berlin", "Asia/Tokyo", "America/Argentina/Buenos_Aires", "Etc/GMT-9"} {
		if err := CheckTimezone(ok); err != nil {
			t.Errorf("%s: %v", ok, err)
		}
	}
	for _, bad := range []string{"", "Local", "+09:00", "-05:00", "Europe/Nowhere", "Asia/Tokyo ", "../etc/passwd"} {
		if CheckTimezone(bad) == nil {
			t.Errorf("%q taken", bad)
		}
	}
}
