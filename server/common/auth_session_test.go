package common

import (
	"github.com/OpenListTeam/OpenList/v4/internal/conf"
	"github.com/OpenListTeam/OpenList/v4/internal/db"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"testing"
)

func TestSessionTokensAreUniqueAndRevocable(t *testing.T) {
	oldConf, oldKey := conf.Conf, SecretKey
	conf.Conf = &conf.Config{TokenExpiresIn: 1}
	SecretKey = []byte("session-test-secret")
	t.Cleanup(func() { conf.Conf, SecretKey = oldConf, oldKey })
	d, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	db.Init(d)
	user := &model.User{ID: 1, Username: "test", PwdTS: 1}
	first, err := GenerateToken(user)
	if err != nil {
		t.Fatal(err)
	}
	second, err := GenerateToken(user)
	if err != nil {
		t.Fatal(err)
	}
	if first == second {
		t.Fatal("separate logins share a token")
	}
	claims, err := ParseToken(first)
	if err != nil || claims.ID == "" {
		t.Fatalf("invalid session claims: %v", err)
	}
	if err := InvalidateToken(first); err != nil {
		t.Fatal(err)
	}
	if _, err := ParseToken(first); err == nil {
		t.Fatal("revoked token accepted")
	}
	if _, err := ParseToken(second); err != nil {
		t.Fatal("other login was revoked")
	}
	// Rotating SecretKey must immediately reject previously cached tokens.
	prevSecret := SecretKey
	SecretKey = []byte("rotated-session-test-secret")
	if _, err := ParseToken(second); err == nil {
		t.Fatal("token signed with old SecretKey was accepted after rotation")
	}
	SecretKey = prevSecret
	if _, err := ParseToken(second); err != nil {
		t.Fatalf("token rejected after restoring original SecretKey: %v", err)
	}
	if _, err := ParseToken("malformed"); err == nil {
		t.Fatal("malformed token accepted")
	}
}

func BenchmarkParseTokenParallel(b *testing.B) {
	oldConf, oldKey := conf.Conf, SecretKey
	conf.Conf = &conf.Config{TokenExpiresIn: 1}
	SecretKey = []byte("bench-session-secret")
	b.Cleanup(func() { conf.Conf, SecretKey = oldConf, oldKey })

	d, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		b.Fatal(err)
	}
	db.Init(d)
	tok, err := GenerateToken(&model.User{ID: 1, Username: "admin", PwdTS: 100})
	if err != nil {
		b.Fatal(err)
	}
	if _, err := ParseToken(tok); err != nil {
		b.Fatal(err)
	}

	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			if _, err := ParseToken(tok); err != nil {
				b.Fatal(err)
			}
		}
	})
}
