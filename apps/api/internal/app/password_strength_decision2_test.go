package app

import "testing"

// 决策2：后端密码强度规则（合成样本）。
func TestPasswordStrengthRejectsTooShort(t *testing.T) {
	if err := validatePasswordForAccount("abc12345", "user@example.test"); err == nil {
		t.Fatal("expected short password to be rejected")
	}
}

func TestPasswordStrengthRejectsAllDigits(t *testing.T) {
	if err := validatePasswordForAccount("9081726354", "user@example.test"); err == nil {
		t.Fatal("expected all-digit password to be rejected")
	}
}

func TestPasswordStrengthRejectsNoDigit(t *testing.T) {
	if err := validatePasswordForAccount("Zebracornfield", "user@example.test"); err == nil {
		t.Fatal("expected letters-only password to be rejected")
	}
}

func TestPasswordStrengthRejectsCommonWeak(t *testing.T) {
	for _, p := range []string{"password123", "Admin123456", "qwerty2026"} {
		if err := validatePasswordForAccount(p, "user@example.test"); err == nil {
			t.Fatalf("expected common password %q to be rejected", p)
		}
	}
}

func TestPasswordStrengthRejectsLocalPartSimilar(t *testing.T) {
	for _, p := range []string{"Alice.Smith1", "alicesmith2024", "ALICE_SMITH_9"} {
		if err := validatePasswordForAccount(p, "alice.smith@example.test"); err == nil {
			t.Fatalf("expected localpart-similar password %q to be rejected", p)
		}
	}
}

func TestPasswordStrengthAcceptsReasonable(t *testing.T) {
	if err := validatePasswordForAccount("Tg7vRq2mWx9k", "alice.smith@example.test"); err != nil {
		t.Fatalf("expected acceptable password, got %v", err)
	}
}

func TestCommonWeakPasswordsSize(t *testing.T) {
	if n := len(commonWeakPasswords); n < 200 {
		t.Fatalf("commonWeakPasswords has %d entries, want >=200", n)
	}
}
