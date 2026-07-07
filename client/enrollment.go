package main

// Onaylı kayıt (enrollment) istemci tarafı — Faz 1.
// İstemcinin per-device token'ı yoksa, lab geneli enrollKey ile /ws/enroll kanalına
// bağlanır, sunucuyu karşılıklı doğrular (sahte sunucu koruması), öğretmen onayını
// bekler ve aldığı token'ı client.json'a kaydeder. Kayıt kanalı komut ÇALIŞTIRMAZ.

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"strings"
	"time"

	"github.com/gorilla/websocket"
)

// enrollmentKey: lab geneli kayıt anahtarı. Öncelik: POLYOS_ENROLL_KEY env >
// /etc/polyos/enroll.key > derleme zamanı gömülü (buildEnrollKey).
var enrollmentKey = ""

// buildEnrollKey: -ldflags "-X main.buildEnrollKey=..." ile deb build'inde gömülür.
var buildEnrollKey = ""

func loadEnrollmentKey() {
	if v := os.Getenv("POLYOS_ENROLL_KEY"); v != "" {
		enrollmentKey = v
		return
	}
	if data, err := os.ReadFile("/etc/polyos/enroll.key"); err == nil {
		if k := strings.TrimSpace(string(data)); k != "" {
			enrollmentKey = k
			return
		}
	}
	enrollmentKey = buildEnrollKey
}

func enrollHMAC(payload string) string {
	mac := hmac.New(sha256.New, []byte(enrollmentKey))
	mac.Write([]byte(payload))
	return hex.EncodeToString(mac.Sum(nil))
}

// hasValidToken istemcinin kullanılabilir bir per-device token'ı olup olmadığını söyler.
func hasValidToken() bool {
	return secretToken != "" && secretToken != "polyos-secure-token"
}

// enrollWSURL serverURL'den (/ws) kayıt kanalı URL'sini (/ws/enroll) türetir.
func enrollWSURL() string {
	u := serverURL
	if strings.HasSuffix(u, "/ws") {
		return u + "/enroll"
	}
	return strings.TrimRight(u, "/") + "/ws/enroll"
}

// saveClientConfig alınan token'ı ve sunucu adresini client.json'a 0600 ile yazar.
func saveClientConfig() {
	shareTechMutex.RLock()
	tech := shareTechnology
	shareTechMutex.RUnlock()

	cfg := ClientConfig{
		ServerURL:       serverURL,
		SecretToken:     secretToken,
		ShareTechnology: tech,
	}
	data, _ := json.MarshalIndent(cfg, "", "  ")
	path := getConfigPath()
	// Dizin yoksa oluşturmayı dene (env override ile test dizinleri için)
	if idx := strings.LastIndex(path, "/"); idx > 0 {
		_ = os.MkdirAll(path[:idx], 0700)
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		log.Printf("[KAYIT] client.json yazılamadı (%s): %v\n", path, err)
	} else {
		log.Printf("[KAYIT] Token kalıcı olarak kaydedildi: %s\n", path)
	}
}

// runEnrollment kayıt akışını yürütür. Başarılıysa secretToken doldurulur ve true döner.
// Öğretmen onayı gelene kadar bloklar; başarısızlıkta false döner (çağıran yeniden dener).
func runEnrollment() bool {
	if enrollmentKey == "" {
		log.Println("[KAYIT] enrollKey tanımlı değil (/etc/polyos/enroll.key veya gömülü). Kayıt yapılamıyor.")
		return false
	}

	// Sunucu adresi varsayılansa keşfet (beacon artık enrollKey ile doğrulanıyor)
	if serverURL == "ws://localhost:8080/ws" {
		discoverServer()
	}

	url := enrollWSURL()
	log.Printf("[KAYIT] Kayıt kanalına bağlanılıyor: %s\n", url)

	c, _, err := websocket.DefaultDialer.Dial(url, nil)
	if err != nil {
		log.Println("[KAYIT] Kayıt kanalına bağlanılamadı:", err)
		return false
	}
	defer c.Close()
	_ = c.SetReadDeadline(time.Now().Add(15 * time.Minute)) // öğretmen onayını bekleyebilir

	// Nonce üret ve kayıt isteği gönder
	nb := make([]byte, 16)
	_, _ = rand.Read(nb)
	nonce := hex.EncodeToString(nb)

	hostname, _ := os.Hostname()
	req := map[string]string{
		"uuid":     clientID,
		"hostname": hostname,
		"mac":      getMACAddress(),
		"nonce":    nonce,
		"hmac":     enrollHMAC("enroll:" + clientID + ":" + nonce),
	}
	if err := c.WriteJSON(req); err != nil {
		log.Println("[KAYIT] İstek gönderilemedi:", err)
		return false
	}

	serverVerified := false
	log.Println("[KAYIT] Sunucu doğrulaması ve öğretmen onayı bekleniyor...")

	for {
		var msg map[string]string
		if err := c.ReadJSON(&msg); err != nil {
			log.Println("[KAYIT] Kayıt kanalı okuma hatası:", err)
			return false
		}
		switch msg["action"] {
		case "enroll_challenge":
			// Sunucu enrollKey'i biliyor mu? (sahte sunucu koruması)
			if hmac.Equal([]byte(enrollHMAC("server:"+nonce)), []byte(msg["serverProof"])) {
				serverVerified = true
				log.Println("[KAYIT] Sunucu kimliği doğrulandı.")
			} else {
				log.Println("[GÜVENLİK] Sunucu enrollKey kanıtı GEÇERSİZ — SAHTE SUNUCU olabilir, kayıt iptal.")
				return false
			}
		case "enroll_token":
			if !serverVerified {
				log.Println("[GÜVENLİK] Sunucu doğrulanmadan token geldi, reddedildi.")
				return false
			}
			token := msg["token"]
			// Token bütünlüğü enrollKey ile doğrulanır
			if !hmac.Equal([]byte(enrollHMAC("token:"+token)), []byte(msg["hmac"])) {
				log.Println("[GÜVENLİK] Token HMAC doğrulanamadı, reddedildi.")
				return false
			}
			secretToken = token
			saveClientConfig()
			log.Println("[KAYIT] Başarılı! Cihaz onaylandı ve token alındı.")
			return true
		case "enroll_rejected":
			log.Println("[KAYIT] Öğretmen kaydı reddetti.")
			return false
		case "enroll_timeout":
			log.Println("[KAYIT] Onay zaman aşımına uğradı, yeniden denenecek.")
			return false
		case "enroll_error":
			log.Printf("[KAYIT] Sunucu hatası: %s (enrollKey yanlış olabilir)\n", msg["reason"])
			return false
		default:
			// bilinmeyen mesaj, yok say
			_ = fmt.Sprint(msg)
		}
	}
}
