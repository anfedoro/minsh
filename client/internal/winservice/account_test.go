package winservice

import "testing"

func TestClientPlatformServiceAccount(t *testing.T) {
	for _, tc := range []struct {
		account   string
		dc, valid bool
	}{
		{"", false, false},
		{"LocalSystem", false, false},
		{"NT AUTHORITY\\SYSTEM", true, false},
		{"NT SERVICE\\other", false, false},
		{"NT SERVICE\\minsh", false, true},
		{"nt service\\minsh", true, false},
		{"DOMAIN\\Administrator", false, false},
		{"DOMAIN\\reader$\x00", false, false},
		{"DOMAIN\\reader$", false, true},
		{"DOMAIN\\reader$", true, true},
		{"DOMAIN\\other\\reader$", true, false},
		{".\\account$", true, false},
	} {
		got, err := serviceAccount(Config{Name: "minsh", Account: tc.account}, tc.dc)
		if (err == nil) != tc.valid || (tc.valid && got != tc.account) || (!tc.valid && got != "") {
			t.Errorf("account %q (DC %t): %q, %v", tc.account, tc.dc, got, err)
		}
	}
}
