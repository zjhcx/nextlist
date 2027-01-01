package model

import (
	"fmt"
	"strings"
	"testing"

	"github.com/OpenListTeam/OpenList/v4/internal/errs"
	"github.com/OpenListTeam/OpenList/v4/pkg/utils"
)

func referenceTwoHashPwd(password, salt string) string {
	static := utils.HashData(utils.SHA256, []byte(fmt.Sprintf("%s-%s", password, StaticHashSalt)))
	return utils.HashData(utils.SHA256, []byte(fmt.Sprintf("%s-%s", static, salt)))
}

func TestUserPasswordValidationParity(t *testing.T) {
	passwords := []string{
		"",
		"openlist-password-123!",
		"中文密码✨",
		strings.Repeat("long-password-segment-", 20), // > 256 bytes fallback path
	}
	for _, pwd := range passwords {
		var u User
		u.SetPassword(pwd)
		if want := referenceTwoHashPwd(pwd, u.Salt); u.PwdHash != want {
			t.Fatalf("TwoHashPwd(%q) = %q, want %q", pwd, u.PwdHash, want)
		}
		if err := u.ValidateRawPassword(pwd); err != nil {
			t.Fatalf("ValidateRawPassword(%q) failed: %v", pwd, err)
		}
		if err := u.ValidateRawPassword(pwd + "x"); err != errs.WrongPassword {
			t.Fatalf("expected WrongPassword, got %v", err)
		}
		if err := u.ValidatePwdStaticHash(""); err != errs.EmptyPassword {
			t.Fatalf("expected EmptyPassword, got %v", err)
		}
	}
}

func BenchmarkValidateRawPassword(b *testing.B) {
	var u User
	u.SetPassword("correct-horse-battery-staple")
	b.ReportAllocs()
	for b.Loop() {
		if err := u.ValidateRawPassword("correct-horse-battery-staple"); err != nil {
			b.Fatal(err)
		}
	}
}
