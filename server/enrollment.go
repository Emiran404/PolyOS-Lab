package main

// Onaylı kayıt (enrollment) akışı — Faz 1.
// Amaç: öğrenci istemcisi hiçbir manuel ayar yapmadan, öğretmenin panelden onayıyla
// kendine özel (per-device) bir token alır. Kayıt kanalı ASLA komut çalıştırmaz;
// yalnızca enrollKey ile karşılıklı doğrulanır ve token'ı taşır (K-1 korunur).

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// enrollmentKey: lab geneli, DÜŞÜK değerli bootstrap sırrı. Yalnızca kayıt kanalını ve
// keşif beacon'ını doğrular; tek başına (onaysız) komut/ekran yetkisi VERMEZ.
var enrollmentKey = ""

// buildEnrollKey: derleme zamanında -ldflags "-X main.buildEnrollKey=..." ile gömülebilir.
var buildEnrollKey = ""

// Enrollment onaylanmış bir cihazın kalıcı kaydıdır (per-device token).
type Enrollment struct {
	UUID       string    `json:"uuid"`
	Token      string    `json:"token"`
	Hostname   string    `json:"hostname"`
	MAC        string    `json:"mac"`
	ApprovedAt time.Time `json:"approvedAt"`
}

// PendingDevice onay bekleyen bir cihazdır; enroll WS goroutine'i tokenCh üzerinde bekler.
type PendingDevice struct {
	UUID     string    `json:"uuid"`
	Hostname string    `json:"hostname"`
	MAC      string    `json:"mac"`
	IP       string    `json:"ip"`
	SeenAt   time.Time `json:"seenAt"`
	tokenCh  chan string
}

var (
	enrollments      = make(map[string]*Enrollment) // key: UUID
	enrollMutex      sync.RWMutex
	pendingDevices   = make(map[string]*PendingDevice) // key: UUID
	pendingMutex     sync.Mutex
	setupMode        bool // açıkken kayıtlar otomatik onaylanır
	setupModeMutex   sync.Mutex
	pendingConnLimit = make(chan struct{}, 64) // aynı anda azami bekleyen kayıt bağlantısı (basit rate-limit)
)

// enrollHMAC enrollKey ile HMAC-SHA256 üretir.
func enrollHMAC(payload string) string {
	mac := hmac.New(sha256.New, []byte(enrollmentKey))
	mac.Write([]byte(payload))
	return hex.EncodeToString(mac.Sum(nil))
}

// ---- Kalıcı depolama (enrollments.json) ----

func getEnrollmentsFilePath() string {
	return replaceBase(getDevicesFilePath(), "enrollments.json")
}

func loadEnrollments() {
	enrollMutex.Lock()
	defer enrollMutex.Unlock()
	enrollments = make(map[string]*Enrollment)
	if data, err := os.ReadFile(getEnrollmentsFilePath()); err == nil {
		_ = json.Unmarshal(data, &enrollments)
	}
}

func persistEnrollments() {
	// Çağıran enrollMutex'i tutuyor olmalı.
	data, _ := json.MarshalIndent(enrollments, "", "  ")
	path := getEnrollmentsFilePath()
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0600); err != nil { // 0600: token'lar hassas
		return
	}
	_ = os.Rename(tmp, path)
}

// tokenToUUID verilen per-device token geçerliyse (uuid, true) döndürür.
func tokenToUUID(token string) (string, bool) {
	if token == "" {
		return "", false
	}
	enrollMutex.RLock()
	defer enrollMutex.RUnlock()
	for uuid, e := range enrollments {
		if hmac.Equal([]byte(e.Token), []byte(token)) {
			return uuid, true
		}
	}
	return "", false
}

// createEnrollment bir cihaz için per-device token üretir, kaydeder ve token'ı döndürür.
func createEnrollment(uuid, hostname, mac string) string {
	token := randomToken()
	enrollMutex.Lock()
	enrollments[uuid] = &Enrollment{
		UUID:       uuid,
		Token:      token,
		Hostname:   hostname,
		MAC:        mac,
		ApprovedAt: time.Now(),
	}
	persistEnrollments()
	enrollMutex.Unlock()
	return token
}

func revokeEnrollment(uuid string) {
	enrollMutex.Lock()
	if _, ok := enrollments[uuid]; ok {
		delete(enrollments, uuid)
		persistEnrollments()
	}
	enrollMutex.Unlock()
}

// ---- Kurulum modu ----

func getSetupMode() bool {
	setupModeMutex.Lock()
	defer setupModeMutex.Unlock()
	return setupMode
}

func setSetupMode(v bool) {
	setupModeMutex.Lock()
	setupMode = v
	setupModeMutex.Unlock()
	saveServerConfig() // kalıcı: restart sonrası korunur
}

// ---- Pending yönetimi ----

func addPending(p *PendingDevice) {
	pendingMutex.Lock()
	// Aynı UUID zaten beklemedeyse eski kanalı kapat.
	if old, ok := pendingDevices[p.UUID]; ok && old.tokenCh != nil {
		close(old.tokenCh)
	}
	pendingDevices[p.UUID] = p
	pendingMutex.Unlock()
}

func removePending(uuid string) *PendingDevice {
	pendingMutex.Lock()
	defer pendingMutex.Unlock()
	p := pendingDevices[uuid]
	delete(pendingDevices, uuid)
	return p
}

func listPending() []PendingDevice {
	pendingMutex.Lock()
	defer pendingMutex.Unlock()
	out := make([]PendingDevice, 0, len(pendingDevices))
	for _, p := range pendingDevices {
		out = append(out, *p)
	}
	return out
}

// ---- WebSocket kayıt kanalı: /ws/enroll ----

func handleEnrollWS(w http.ResponseWriter, r *http.Request) {
	// Basit eşzamanlılık sınırı (bekleyen bağlantı seli / DoS koruması)
	select {
	case pendingConnLimit <- struct{}{}:
		defer func() { <-pendingConnLimit }()
	default:
		http.Error(w, "Çok fazla bekleyen kayıt", http.StatusTooManyRequests)
		return
	}

	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer conn.Close()
	_ = conn.SetReadDeadline(time.Now().Add(pongWait))

	// 1) İstemci kayıt isteği: {uuid, hostname, mac, nonce, hmac}
	var req struct {
		UUID     string `json:"uuid"`
		Hostname string `json:"hostname"`
		MAC      string `json:"mac"`
		Nonce    string `json:"nonce"`
		HMAC     string `json:"hmac"`
	}
	if err := conn.ReadJSON(&req); err != nil || req.UUID == "" || req.Nonce == "" {
		return
	}

	// İstemci enrollKey'i biliyor mu? (kanal kimlik doğrulaması)
	expected := enrollHMAC("enroll:" + req.UUID + ":" + req.Nonce)
	if !hmac.Equal([]byte(expected), []byte(req.HMAC)) {
		log.Printf("[KAYIT] Geçersiz enrollKey HMAC, reddedildi: UUID=%s IP=%s\n", req.UUID, r.RemoteAddr)
		_ = conn.WriteJSON(map[string]string{"action": "enroll_error", "reason": "invalid_key"})
		return
	}

	// 2) Sunucu kanıtı: istemci de sunucunun enrollKey bildiğini doğrular (karşılıklı auth → sahte sunucu koruması)
	_ = conn.WriteJSON(map[string]string{
		"action":      "enroll_challenge",
		"serverProof": enrollHMAC("server:" + req.Nonce),
	})

	ip := clientIP(r.RemoteAddr)

	// Zaten kayıtlıysa mevcut token'ı geri gönder (yeniden kurulum/senkron)
	enrollMutex.RLock()
	existing := enrollments[req.UUID]
	enrollMutex.RUnlock()
	if existing != nil {
		sendEnrollToken(conn, existing.Token)
		return
	}

	// 3) Kurulum modu açıksa otomatik onayla
	if getSetupMode() {
		token := createEnrollment(req.UUID, req.Hostname, req.MAC)
		log.Printf("[KAYIT] Kurulum modu: otomatik onaylandı %s (%s)\n", req.Hostname, req.UUID)
		sendEnrollToken(conn, token)
		return
	}

	// 4) Aksi halde pending'e ekle ve öğretmen onayını bekle
	p := &PendingDevice{
		UUID:     req.UUID,
		Hostname: req.Hostname,
		MAC:      req.MAC,
		IP:       ip,
		SeenAt:   time.Now(),
		tokenCh:  make(chan string, 1),
	}
	addPending(p)
	log.Printf("[KAYIT] Yeni cihaz onay bekliyor: %s (%s) IP=%s\n", req.Hostname, req.UUID, ip)

	// İstemciyi canlı tut: onay gelene, bağlantı kopana ya da TTL dolana kadar bekle.
	ttl := time.NewTimer(10 * time.Minute)
	defer ttl.Stop()

	// Bağlantı kopuşunu algılamak için okuma goroutine'i
	closed := make(chan struct{})
	go func() {
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				close(closed)
				return
			}
		}
	}()

	select {
	case token, ok := <-p.tokenCh:
		if !ok || token == "" {
			_ = conn.WriteJSON(map[string]string{"action": "enroll_rejected"})
			return
		}
		sendEnrollToken(conn, token)
	case <-ttl.C:
		removePending(req.UUID)
		_ = conn.WriteJSON(map[string]string{"action": "enroll_timeout"})
	case <-closed:
		removePending(req.UUID)
	}
}

func sendEnrollToken(conn wsWriter, token string) {
	// Token bütünlüğü enrollKey HMAC ile korunur; istemci sahte token'ı reddeder.
	_ = conn.WriteJSON(map[string]string{
		"action": "enroll_token",
		"token":  token,
		"hmac":   enrollHMAC("token:" + token),
	})
}

// wsWriter yalnızca WriteJSON için küçük arayüz (test edilebilirlik).
type wsWriter interface {
	WriteJSON(v interface{}) error
}

// ---- REST: pending / approve / reject / revoke / setup-mode (hepsi localOnly) ----

func handleEnrollPending(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Access-Control-Allow-Origin", "*")
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"setupMode": getSetupMode(),
		"pending":   listPending(),
	})
}

// handleEnrollList onaylanmış (kayıtlı) cihazları döndürür (token HARİÇ, revoke UI için).
func handleEnrollList(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Access-Control-Allow-Origin", "*")
	enrollMutex.RLock()
	type item struct {
		UUID       string    `json:"uuid"`
		Hostname   string    `json:"hostname"`
		MAC        string    `json:"mac"`
		ApprovedAt time.Time `json:"approvedAt"`
	}
	out := make([]item, 0, len(enrollments))
	for _, e := range enrollments {
		out = append(out, item{UUID: e.UUID, Hostname: e.Hostname, MAC: e.MAC, ApprovedAt: e.ApprovedAt})
	}
	enrollMutex.RUnlock()
	_ = json.NewEncoder(w).Encode(out)
}

func handleEnrollApprove(w http.ResponseWriter, r *http.Request) {
	setCORS(w)
	if r.Method == "OPTIONS" {
		return
	}
	var req struct {
		UUID string `json:"uuid"`
	}
	if json.NewDecoder(r.Body).Decode(&req) != nil || req.UUID == "" {
		http.Error(w, "uuid gerekli", http.StatusBadRequest)
		return
	}
	p := removePending(req.UUID)
	if p == nil {
		http.Error(w, "Cihaz bulunamadı (zaman aşımı olabilir)", http.StatusNotFound)
		return
	}
	token := createEnrollment(p.UUID, p.Hostname, p.MAC)
	if p.tokenCh != nil {
		p.tokenCh <- token
	}
	log.Printf("[KAYIT] Onaylandı: %s (%s)\n", p.Hostname, p.UUID)
	w.Write([]byte(`{"status":"ok"}`))
}

func handleEnrollReject(w http.ResponseWriter, r *http.Request) {
	setCORS(w)
	if r.Method == "OPTIONS" {
		return
	}
	var req struct {
		UUID string `json:"uuid"`
	}
	if json.NewDecoder(r.Body).Decode(&req) != nil || req.UUID == "" {
		http.Error(w, "uuid gerekli", http.StatusBadRequest)
		return
	}
	if p := removePending(req.UUID); p != nil && p.tokenCh != nil {
		close(p.tokenCh) // istemciye reddedildi sinyali
	}
	log.Printf("[KAYIT] Reddedildi: %s\n", req.UUID)
	w.Write([]byte(`{"status":"ok"}`))
}

func handleEnrollRevoke(w http.ResponseWriter, r *http.Request) {
	setCORS(w)
	if r.Method == "OPTIONS" {
		return
	}
	var req struct {
		UUID string `json:"uuid"`
	}
	if json.NewDecoder(r.Body).Decode(&req) != nil || req.UUID == "" {
		http.Error(w, "uuid gerekli", http.StatusBadRequest)
		return
	}
	revokeEnrollment(req.UUID)
	// Açık bağlantısı varsa düşür (bir sonraki bağlantıda token reddedilecek)
	mutex.Lock()
	if c, ok := clients[req.UUID]; ok {
		c.close()
	}
	mutex.Unlock()
	log.Printf("[KAYIT] İptal edildi (revoke): %s\n", req.UUID)
	w.Write([]byte(`{"status":"ok"}`))
}

func handleSetupMode(w http.ResponseWriter, r *http.Request) {
	setCORS(w)
	if r.Method == "OPTIONS" {
		return
	}
	if r.Method == "GET" {
		_ = json.NewEncoder(w).Encode(map[string]bool{"enabled": getSetupMode()})
		return
	}
	var req struct {
		Enabled bool `json:"enabled"`
	}
	if json.NewDecoder(r.Body).Decode(&req) != nil {
		http.Error(w, "geçersiz istek", http.StatusBadRequest)
		return
	}
	setSetupMode(req.Enabled)
	log.Printf("[KAYIT] Kurulum modu: %t\n", req.Enabled)
	w.Write([]byte(`{"status":"ok"}`))
}

func setCORS(w http.ResponseWriter) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
	w.Header().Set("Access-Control-Allow-Methods", "POST, GET, OPTIONS")
	w.Header().Set("Content-Type", "application/json")
}

// ---- Birleşik sunucu yapılandırması (server.json) ----

type serverConfig struct {
	AuthToken string `json:"auth_token"`
	EnrollKey string `json:"enroll_key"`
	SetupMode bool   `json:"setup_mode"`
}

var (
	srvCfg      serverConfig
	srvCfgMutex sync.Mutex
)

func loadServerConfig() {
	srvCfgMutex.Lock()
	defer srvCfgMutex.Unlock()
	if data, err := os.ReadFile(getServerConfigPath()); err == nil {
		_ = json.Unmarshal(data, &srvCfg)
	}
}

func saveServerConfig() {
	cur := getSetupMode() // setupModeMutex'i srvCfgMutex'ten ÖNCE al (kilit sırası)
	srvCfgMutex.Lock()
	defer srvCfgMutex.Unlock()
	srvCfg.SetupMode = cur
	data, _ := json.MarshalIndent(srvCfg, "", "  ")
	path := getServerConfigPath()
	tmp := path + ".tmp"
	if os.WriteFile(tmp, data, 0600) == nil {
		_ = os.Rename(tmp, path)
	}
}

// resolveKeys authToken ve enrollmentKey'i (flag > server.json > üretim) çözer,
// diske yazar ve provisyonlama bilgisini ekrana basar.
func resolveKeys(flagToken, flagEnroll string) {
	loadServerConfig()

	if flagToken != "" {
		srvCfg.AuthToken = flagToken
	}
	tokenGenerated := false
	if srvCfg.AuthToken == "" {
		srvCfg.AuthToken = randomToken()
		tokenGenerated = true
	}

	if flagEnroll != "" {
		srvCfg.EnrollKey = flagEnroll
	}
	if srvCfg.EnrollKey == "" {
		if buildEnrollKey != "" {
			srvCfg.EnrollKey = buildEnrollKey
		} else {
			srvCfg.EnrollKey = randomToken()
		}
	}

	authToken = srvCfg.AuthToken
	enrollmentKey = srvCfg.EnrollKey
	setupMode = srvCfg.SetupMode
	saveServerConfig()

	if tokenGenerated {
		fmt.Println("=====================================================================")
		fmt.Println(" PolyOS Lab - Güvenlik anahtarları (bu makineye 0600 ile kaydedildi)")
		fmt.Println("---------------------------------------------------------------------")
		fmt.Printf("  AUTH TOKEN  (dahili): %s\n", srvCfg.AuthToken)
		fmt.Printf("  ENROLL KEY  (istemci deb'ine gömülecek): %s\n", srvCfg.EnrollKey)
		fmt.Println("  İstemciler artık otomatik kayıt olur; panelden onaylayın.")
		fmt.Println("  Kurulum modu açıksa onaylar otomatik yapılır.")
		fmt.Println("=====================================================================")
	}
}

// replaceBase bir yolun dosya adını değiştirir (aynı dizinde farklı dosya).
func replaceBase(path, newBase string) string {
	return filepath.Join(filepath.Dir(path), newBase)
}

// clientIP RemoteAddr'dan portu ayıklayıp temiz IP döndürür.
func clientIP(remoteAddr string) string {
	if host, _, err := net.SplitHostPort(remoteAddr); err == nil {
		remoteAddr = host
	}
	if remoteAddr == "[::1]" || remoteAddr == "" {
		return "127.0.0.1"
	}
	return remoteAddr
}
