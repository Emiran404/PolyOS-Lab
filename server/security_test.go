package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// testRequest belirli bir RemoteAddr ile sahte istek üretir.
func testRequest(remoteAddr, bearer, queryTok string) *http.Request {
	target := "/ws"
	if queryTok != "" {
		target += "?token=" + queryTok
	}
	r := httptest.NewRequest("GET", target, nil)
	r.RemoteAddr = remoteAddr
	if bearer != "" {
		r.Header.Set("Authorization", "Bearer "+bearer)
	}
	return r
}

// TestAuthorize K-3: token doğrulama, header önceliği ve loopback muafiyeti.
func TestAuthorize(t *testing.T) {
	authToken = "gizli-token-123"

	cases := []struct {
		name       string
		remoteAddr string
		bearer     string
		query      string
		want       bool
	}{
		{"loopback muaf (yanlış token bile olsa)", "127.0.0.1:5000", "yanlis", "", true},
		{"loopback ipv6 muaf", "[::1]:5000", "", "", true},
		{"LAN doğru token (header)", "192.168.1.50:5000", "gizli-token-123", "", true},
		{"LAN doğru token (query fallback)", "192.168.1.50:5000", "", "gizli-token-123", true},
		{"LAN yanlış token reddedilir", "192.168.1.50:5000", "yanlis", "", false},
		{"LAN token yok reddedilir", "192.168.1.50:5000", "", "", false},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			got := authorize(w, testRequest(c.remoteAddr, c.bearer, c.query), authToken, "test")
			if got != c.want {
				t.Fatalf("authorize=%v, beklenen=%v (resp code=%d)", got, c.want, w.Code)
			}
		})
	}
}

// TestEmptyTokenRejected boş beklenen token asla kabul edilmemeli (fail-safe).
func TestEmptyTokenRejected(t *testing.T) {
	authToken = "gerçek"
	w := httptest.NewRecorder()
	// LAN istemci boş token gönderirse ve beklenen de boşsa bile reddedilmeli
	if authorize(w, testRequest("10.0.0.5:1", "", ""), "", "test") {
		t.Fatal("boş beklenen token ile LAN bağlantısı kabul edildi — güvenlik açığı")
	}
}

// TestDiscoverHMAC K-1: /discover, enrollKey ile nonce'u imzalamalı (token ifşa etmeden).
func TestDiscoverHMAC(t *testing.T) {
	authToken = "beacon-secret-xyz"
	enrollmentKey = "enroll-key-xyz"
	viewToken = "view-abc"
	initDevices()
	srv := httptest.NewServer(registerRoutes())
	defer srv.Close()

	nonce := "rastgele-nonce-42"
	resp, err := http.Get(srv.URL + "/discover?nonce=" + nonce)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	got := strings.TrimSpace(string(body))

	mac := hmac.New(sha256.New, []byte(enrollmentKey))
	mac.Write([]byte(nonce))
	expected := hex.EncodeToString(mac.Sum(nil))

	if got != expected {
		t.Fatalf("/discover imzası yanlış: got=%s want=%s", got, expected)
	}
	if strings.Contains(got, authToken) || strings.Contains(got, enrollmentKey) {
		t.Fatal("sır /discover yanıtında ifşa edildi")
	}
}

// TestSharePageNoMasterToken K-3: /share sayfası ana token'ı içermemeli.
func TestSharePageNoMasterToken(t *testing.T) {
	authToken = "ANA-TOKEN-SIZMAMALI"
	viewToken = "sadece-izleme"
	initDevices()
	srv := httptest.NewServer(registerRoutes())
	defer srv.Close()

	resp, err := http.Get(srv.URL + "/share")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	html := string(body)

	if strings.Contains(html, authToken) {
		t.Fatal("ANA authToken /share HTML'inde sızdı (K-3)")
	}
	if !strings.Contains(html, viewToken) {
		t.Fatal("/share sayfası viewToken içermiyor — izleme çalışmaz")
	}
}

// TestClientHandshakeAndBinaryScreen K-4 + Perf: UUID kimliği ve binary ekran veri yolu.
func TestClientHandshakeAndBinaryScreen(t *testing.T) {
	authToken = "e2e-token"
	viewToken = "e2e-view"
	initDevices()
	srv := httptest.NewServer(registerRoutes())
	defer srv.Close()

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws"
	// Loopback bağlantı: token gerekmez ama header ile de gönderelim
	hdr := http.Header{}
	hdr.Set("Authorization", "Bearer e2e-token")
	c, _, err := websocket.DefaultDialer.Dial(wsURL, hdr)
	if err != nil {
		t.Fatal("WS bağlanılamadı:", err)
	}
	defer c.Close()

	const myID = "uuid-11112222"
	handshake := map[string]string{
		"hostname": "test-pardus",
		"mac":      "aa:bb:cc:dd:ee:ff",
		"version":  "1.7.0",
		"clientId": myID,
	}
	if err := c.WriteJSON(handshake); err != nil {
		t.Fatal(err)
	}

	// İlk mesaj sunucudan wallpaper_lock olmalı (bağlantı canlı)
	c.SetReadDeadline(time.Now().Add(3 * time.Second))
	if _, _, err := c.ReadMessage(); err != nil {
		t.Fatal("sunucudan ilk mesaj alınamadı:", err)
	}

	// Perf: ekran karesini binary frame olarak gönder
	jpegMagic := []byte{0xFF, 0xD8, 0xFF, 0xE0, 0x01, 0x02, 0x03}
	if err := c.WriteMessage(websocket.BinaryMessage, jpegMagic); err != nil {
		t.Fatal(err)
	}

	// Sunucunun işlemesi için kısa bekleme, sonra /api/screen ile geri oku
	var screenBody []byte
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		resp, err := http.Get(srv.URL + "/api/screen?clientId=" + url.QueryEscape(myID))
		if err == nil && resp.StatusCode == http.StatusOK {
			screenBody, _ = io.ReadAll(resp.Body)
			resp.Body.Close()
			if len(screenBody) > 0 {
				break
			}
		} else if resp != nil {
			resp.Body.Close()
		}
		time.Sleep(50 * time.Millisecond)
	}

	if len(screenBody) != len(jpegMagic) {
		t.Fatalf("/api/screen ham JPEG döndürmedi: got %d bytes, want %d", len(screenBody), len(jpegMagic))
	}
	for i := range jpegMagic {
		if screenBody[i] != jpegMagic[i] {
			t.Fatalf("ekran verisi bozuldu byte %d: got %x want %x", i, screenBody[i], jpegMagic[i])
		}
	}

	// K-4: istemci UUID kimliğiyle listelenmeli
	resp, err := http.Get(srv.URL + "/api/clients")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	list, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(list), myID) {
		t.Fatalf("istemci UUID kimliğiyle /api/clients'ta yok: %s", string(list))
	}
}

// TestSignBeaconDeterministic beacon imzası (enrollKey) aynı girdi için stabil olmalı.
func TestSignBeaconDeterministic(t *testing.T) {
	enrollmentKey = "kkk"
	p := "192.168.1.1:8080:1700000000"
	if signBeacon(p) != signBeacon(p) {
		t.Fatal("signBeacon deterministik değil")
	}
	old := signBeacon(p)
	enrollmentKey = "farklı"
	if signBeacon(p) == old {
		t.Fatal("farklı enrollKey aynı imzayı üretti")
	}
}

// enrollTestSetup ortak kurulum: temiz store'lar + httptest sunucusu.
func enrollTestSetup(t *testing.T) *httptest.Server {
	t.Helper()
	authToken = "master-tok"
	enrollmentKey = "lab-enroll-key"
	viewToken = "vt"
	initDevices()
	enrollMutex.Lock()
	enrollments = make(map[string]*Enrollment)
	enrollMutex.Unlock()
	pendingMutex.Lock()
	pendingDevices = make(map[string]*PendingDevice)
	pendingMutex.Unlock()
	setupMode = false
	return httptest.NewServer(registerRoutes())
}

func enrollDial(t *testing.T, srv *httptest.Server) *websocket.Conn {
	t.Helper()
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws/enroll"
	c, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		t.Fatal("enroll WS bağlanılamadı:", err)
	}
	return c
}

// TestEnrollSetupModeAutoApprove kurulum modunda kayıt otomatik onaylanmalı ve token /ws'de geçerli olmalı.
func TestEnrollSetupModeAutoApprove(t *testing.T) {
	srv := enrollTestSetup(t)
	defer srv.Close()
	setupMode = true

	c := enrollDial(t, srv)
	defer c.Close()

	uuid, nonce := "dev-auto", "n-auto"
	c.WriteJSON(map[string]string{
		"uuid": uuid, "hostname": "pc1", "mac": "aa", "nonce": nonce,
		"hmac": enrollHMAC("enroll:" + uuid + ":" + nonce),
	})

	token := readEnrollToken(t, c, nonce)
	if _, ok := tokenToUUID(token); !ok {
		t.Fatal("üretilen token enrollments'ta geçerli değil")
	}
}

// TestEnrollApprovalFlow onay gerektiren akış: pending listeye düşer, approve sonrası token gelir.
func TestEnrollApprovalFlow(t *testing.T) {
	srv := enrollTestSetup(t)
	defer srv.Close()

	c := enrollDial(t, srv)
	defer c.Close()

	uuid, nonce := "dev-manual", "n-man"
	c.WriteJSON(map[string]string{
		"uuid": uuid, "hostname": "pc2", "mac": "bb", "nonce": nonce,
		"hmac": enrollHMAC("enroll:" + uuid + ":" + nonce),
	})

	// challenge'ı oku (server doğrulaması)
	var ch map[string]string
	c.SetReadDeadline(time.Now().Add(3 * time.Second))
	if err := c.ReadJSON(&ch); err != nil || ch["action"] != "enroll_challenge" {
		t.Fatalf("challenge alınamadı: %v (%v)", ch, err)
	}

	// pending listede görünmeli, sonra approve et
	deadline := time.Now().Add(2 * time.Second)
	approved := false
	for time.Now().Before(deadline) {
		resp, _ := http.Get(srv.URL + "/api/enroll/pending")
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if strings.Contains(string(body), uuid) {
			ar, _ := http.Post(srv.URL+"/api/enroll/approve", "application/json",
				strings.NewReader(`{"uuid":"`+uuid+`"}`))
			ar.Body.Close()
			approved = true
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !approved {
		t.Fatal("cihaz pending listeye düşmedi")
	}

	// token gelmeli
	var tokMsg map[string]string
	c.SetReadDeadline(time.Now().Add(3 * time.Second))
	if err := c.ReadJSON(&tokMsg); err != nil || tokMsg["action"] != "enroll_token" {
		t.Fatalf("onay sonrası token gelmedi: %v (%v)", tokMsg, err)
	}
	if _, ok := tokenToUUID(tokMsg["token"]); !ok {
		t.Fatal("onaylanan token geçersiz")
	}
}

// TestEnrollBadKey yanlış enrollKey HMAC'i reddedilmeli.
func TestEnrollBadKey(t *testing.T) {
	srv := enrollTestSetup(t)
	defer srv.Close()
	c := enrollDial(t, srv)
	defer c.Close()

	c.WriteJSON(map[string]string{
		"uuid": "x", "hostname": "h", "mac": "m", "nonce": "n",
		"hmac": "yanlış-imza",
	})
	var msg map[string]string
	c.SetReadDeadline(time.Now().Add(3 * time.Second))
	if err := c.ReadJSON(&msg); err != nil || msg["action"] != "enroll_error" {
		t.Fatalf("yanlış enrollKey reddedilmedi: %v (%v)", msg, err)
	}
}

// TestRevoke iptal sonrası token /ws'de geçersiz olmalı.
func TestRevoke(t *testing.T) {
	srv := enrollTestSetup(t)
	defer srv.Close()

	token := createEnrollment("dev-rev", "h", "m")
	if _, ok := tokenToUUID(token); !ok {
		t.Fatal("kayıt oluşturulamadı")
	}
	r, _ := http.Post(srv.URL+"/api/enroll/revoke", "application/json",
		strings.NewReader(`{"uuid":"dev-rev"}`))
	r.Body.Close()
	if _, ok := tokenToUUID(token); ok {
		t.Fatal("revoke sonrası token hâlâ geçerli")
	}
}

// readEnrollToken challenge + token mesajlarını okuyup token'ı doğrular.
func readEnrollToken(t *testing.T, c *websocket.Conn, nonce string) string {
	t.Helper()
	var token string
	c.SetReadDeadline(time.Now().Add(3 * time.Second))
	for i := 0; i < 3; i++ {
		var msg map[string]string
		if err := c.ReadJSON(&msg); err != nil {
			t.Fatal("enroll mesajı okunamadı:", err)
		}
		switch msg["action"] {
		case "enroll_challenge":
			if !hmac.Equal([]byte(enrollHMAC("server:"+nonce)), []byte(msg["serverProof"])) {
				t.Fatal("sunucu enrollKey kanıtı geçersiz")
			}
		case "enroll_token":
			if !hmac.Equal([]byte(enrollHMAC("token:"+msg["token"])), []byte(msg["hmac"])) {
				t.Fatal("token HMAC geçersiz")
			}
			token = msg["token"]
			return token
		}
	}
	t.Fatal("enroll_token alınamadı")
	return ""
}

func TestMain(m *testing.M) {
	os.Exit(m.Run())
}
