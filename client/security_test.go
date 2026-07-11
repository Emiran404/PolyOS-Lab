package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// makeBeacon geçerli bir imzalı beacon üretir (sunucu tarafını taklit eder).
func makeBeacon(token, ip, port string, ts int64) string {
	payload := fmt.Sprintf("%s:%s:%d", ip, port, ts)
	mac := hmac.New(sha256.New, []byte(token))
	mac.Write([]byte(payload))
	sig := hex.EncodeToString(mac.Sum(nil))
	return fmt.Sprintf("POLYOS_SERVER:%s:%s", payload, sig)
}

// TestVerifyBeacon K-1: sahte/imzasız/eski beacon'lar reddedilmeli.
func TestVerifyBeacon(t *testing.T) {
	// Beacon artık lab geneli enrollKey ile imzalanır (kaydolmamış istemci de doğrulayabilsin).
	enrollmentKey = "dogru-sunucu-token"
	now := time.Now().Unix()

	t.Run("geçerli beacon kabul", func(t *testing.T) {
		ip, port, ok := verifyBeacon(makeBeacon(enrollmentKey, "192.168.1.10", "8080", now))
		if !ok || ip != "192.168.1.10" || port != "8080" {
			t.Fatalf("geçerli beacon reddedildi: ip=%s port=%s ok=%v", ip, port, ok)
		}
	})

	t.Run("SAHTE SUNUCU (yanlış token) reddedilir", func(t *testing.T) {
		// Saldırgan token'ı bilmediği için farklı anahtarla imzalar
		fake := makeBeacon("saldirgan-tokeni", "192.168.1.66", "8080", now)
		if _, _, ok := verifyBeacon(fake); ok {
			t.Fatal("SAHTE sunucu beacon'ı kabul edildi — K-1 açık!")
		}
	})

	t.Run("imzasız eski format reddedilir", func(t *testing.T) {
		if _, _, ok := verifyBeacon("POLYOS_SERVER:192.168.1.10:8080"); ok {
			t.Fatal("imzasız eski format kabul edildi")
		}
	})

	t.Run("eski zaman damgası (replay) reddedilir", func(t *testing.T) {
		stale := makeBeacon(enrollmentKey, "192.168.1.10", "8080", now-3600)
		if _, _, ok := verifyBeacon(stale); ok {
			t.Fatal("eski (replay) beacon kabul edildi")
		}
	})

	t.Run("bozuk imza reddedilir", func(t *testing.T) {
		b := makeBeacon(enrollmentKey, "192.168.1.10", "8080", now) + "deadbeef"
		if _, _, ok := verifyBeacon(b); ok {
			t.Fatal("bozuk imzalı beacon kabul edildi")
		}
	})
}

// TestVerifyBeaconLenient: enrollKey sağlanmamışsa (provisyonsuz kurulum) beacon
// imzasız kabul edilir (1.6.5 uyumluluğu). enrollKey varken HMAC zorunludur.
func TestVerifyBeaconLenient(t *testing.T) {
	saved := enrollmentKey
	defer func() { enrollmentKey = saved }()

	enrollmentKey = "" // provisyonsuz
	ip, port, ok := verifyBeacon("POLYOS_SERVER:192.168.1.10:8080:9999:sahteimza")
	if !ok || ip != "192.168.1.10" || port != "8080" {
		t.Fatalf("provisyonsuz modda beacon kabul edilmeliydi: ip=%s port=%s ok=%v", ip, port, ok)
	}
	// 1.6.5 formatı (imzasız) da kabul edilmeli
	if _, _, ok := verifyBeacon("POLYOS_SERVER:10.0.0.5:8080"); !ok {
		t.Fatal("provisyonsuz modda eski format beacon kabul edilmeliydi")
	}
	// enrollKey sağlanınca sahte imza reddedilmeli
	enrollmentKey = "gercek-anahtar"
	if _, _, ok := verifyBeacon("POLYOS_SERVER:192.168.1.10:8080:9999:sahteimza"); ok {
		t.Fatal("enrollKey varken sahte imza kabul edildi — K-1 açık")
	}
}

// TestLoadOrCreateClientID K-4: kimlik üretilmeli, kalıcı olmalı, 0600 izinli.
func TestLoadOrCreateClientID(t *testing.T) {
	dir := t.TempDir()
	home := filepath.Join(dir, "home")
	os.MkdirAll(home, 0755)
	t.Setenv("HOME", home)

	id1 := loadOrCreateClientID()
	if len(id1) < 16 {
		t.Fatalf("üretilen kimlik çok kısa: %q", id1)
	}
	id2 := loadOrCreateClientID()
	if id1 != id2 {
		t.Fatalf("kimlik kalıcı değil: %q != %q", id1, id2)
	}

	// İzin kontrolü (varsa)
	p := filepath.Join(home, ".config", "polyos-lab", "client-id")
	if info, err := os.Stat(p); err == nil {
		if info.Mode().Perm() != 0600 {
			t.Fatalf("client-id izni 0600 değil: %v", info.Mode().Perm())
		}
	}
}
