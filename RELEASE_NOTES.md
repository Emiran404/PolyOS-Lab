# PolyOS Lab v1.7.0 - Güvenlik Sertleştirme Sürümü

🛡️ **PolyOS Lab v1.7.0 — Kapsamlı Güvenlik ve Ağ Sağlamlaştırması**

Bu sürüm, laboratuvar ortamındaki gerçek saldırı senaryolarına (öğrencinin sistemi manipüle etmesi, sahte sunucu kurması, kimliğe bürünmesi) karşı 8 kritik açığı kapatır ve ağ dayanıklılığını artırır.

> ⚠️ **KIRICI DEĞİŞİKLİK — Tek seferlik kurulum gerekli!**
> Koda gömülü sabit token (`polyos-secure-token`) tamamen kaldırıldı. Sunucu artık **ilk açılışta benzersiz bir token üretir**. Lab'in çalışmaya devam etmesi için bu token'ı istemcilere BİR KEZ dağıtmanız gerekir. Aksi halde istemciler (güvenlik gereği) sunucuya bağlanamaz.

## 🚀 Göç (Migration) Adımları
1. Sunucuyu bir kez başlatın; ekrana basılan `TOKEN` değerini kopyalayın (ayrıca `~/.config/polyos-lab/server.json` içine 0600 izinle kaydedilir).
2. Her istemcide `/etc/polyos/client.json` dosyasını root olarak, `chmod 600` ile oluşturun:
   ```json
   {"server_url":"","secret_token":"<SUNUCUNUN_ÜRETTİĞİ_TOKEN>","share_technology":"vnc"}
   ```
   (`server_url` boş bırakılırsa istemci sunucuyu HMAC-imzalı beacon ile otomatik keşfeder.)
3. İstemci servisini yeniden başlatın. Bağlanamıyorsa istemci logunda `[GÜVENLİK UYARISI] Varsayılan token kullanılıyor` satırını arayın.

Alternatif: Sunucuyu ve istemcileri kendi belirlediğiniz token ile de yönetebilirsiniz — sunucuyu `-token <deger>` ile başlatıp aynı değeri `client.json`'a yazın.

## 🔒 Kapatılan Güvenlik Açıkları
- **K-1 — Sahte sunucu ile uzaktan kod çalıştırma (RCE):** Sunucu keşif beacon'ı artık HMAC-SHA256 ile imzalanır ve zaman damgası taşır. İstemci, token'ı bilmeyen sahte bir sunucuya (dolayısıyla `run_terminal` gibi root komutlarına) asla bağlanmaz. Subnet taraması da `/discover` nonce-challenge ile sunucu kimliğini kanıtlatır; `/blocked` sayfasını taklit ederek token çalma yolu kapatıldı.
- **K-2 — Kimlik doğrulamasız VNC:** VNC sunucusu (`x11vnc`) artık `-allow` ile yalnızca öğretmen sunucusunun IP'sine ve localhost'a açılır. LAN'daki rastgele bir cihaz artık doğrudan 5900 portuna bağlanıp makineyi ele geçiremez. VNC proxy ucu yalnızca öğretmen paneline (localhost) sınırlandırıldı.
- **K-3 — Token sızıntısı:** Token artık URL query yerine `Authorization: Bearer` başlığında taşınır (loglara/proxy'ye düşmez). `/share` sayfası ana token yerine yalnızca izleme yetkisi veren, her oturumda yenilenen ayrı bir `view-token` kullanır — öğrenciler ana sırrı hiçbir yüzeyde göremez.
- **K-4 — MAC ile kimliğe bürünme:** İstemci kimliği artık MAC yerine, makineye özgü kalıcı bir UUID'dir (`/etc/polyos/client-id`, 0600). Başka bir öğrenci MAC taklidiyle başkasının bağlantısını düşüremez veya yerine sahte ekran besleyemez.
- **K-5 — Yarı-açık bağlantı tespiti:** WebSocket'e ping/pong keepalive ve okuma/yazma zaman aşımları eklendi. Ağ kablosu çekildiğinde istemci ~60 saniye içinde "çevrimdışı" olur (eskiden saatlerce "çevrimiçi" görünüyordu).
- **K-6 — Yayın kilitlenmesi (head-of-line blocking):** Her istemci için ayrı, tamponlu gönderim kuyruğu ve tek yazıcı goroutine eklendi. Tek bir yavaş/tıkalı istemci artık tüm ekran yayınını veya diğer istemcileri bloklamaz.
- **K-7 — devices.json yarış koşulu:** Cihaz kayıtları artık bellekte mutex ile korunur ve diske atomik (geçici dosya + rename) yazılır. Eşzamanlı handshake'lerde cihaz listesi bozulması giderildi.
- **Perf — Ekran akışı optimizasyonu:** Ekran kareleri artık base64 metin yerine ham binary WebSocket çerçevesi olarak gönderilir; %33 boyut şişmesi ve sunucudaki gereksiz kod-çözme maliyeti ortadan kalktı. (Eski base64 istemcilerle geriye dönük uyumluluk korundu.)

---

# PolyOS Lab v1.6.6 - Sürüm Açıklaması

🛡️ **PolyOS Lab v1.6.6 — Katı (Strict) USB Engelleme Düzeltmesi**

Bu sürüm, USB Depolama engelleme sisteminin bazı durumlarda (USB o an takılı ve kullanımdayken) çalışmamasına neden olan esneklikleri ortadan kaldırarak tam istikrarlı ve kesin engelleme sağlar.

---

## 🔧 Hata Düzeltmeleri

### 1. 🛑 USB Bellek Engelleme İşleminin Bazen Başarısız Olması
- **Sorun:** "USB Engelle" butonuna basıldığında klavye ve farenin kopmaması için sadece `usb-storage` depolama modülü hedefleniyordu. Ancak, eğer o an öğrenci bilgisayarında bir USB bellek takılıysa veya içerisindeki bir dosya kopyalanıyorsa/açıksa, çekirdek (kernel) "aygıt meşgul" diyerek modülü silmeyi reddediyor ve engelleme işlemimiz başarısız oluyordu. Bu da sistemin istikrarsız hissettirmesine yol açıyordu.
- **Çözüm:** USB engelleme sistemi `client/main.go` içerisinde tamamen yeniden yazıldı:
  1. Artık sadece modülü kaldırmaya çalışmak yerine, öncelikle sistemdeki tüm takılı depolama aygıtlarının elektriği yazılımsal olarak (`sysfs unbind`) anında kesiliyor (Dosya kopyalıyor olsa bile saniyesinde kopar).
  2. Dosya sistemine zorla tutunan (mounted) birimler `umount -l` ile zorla (`lazy unmount`) çıkartılıyor.
  3. Daha önceden kullanılan zayıf `blacklist usb-storage` tekniği yerine, çok daha katı olan `install usb-storage /bin/true` konfigürasyonuna geçildi. Bu sayede öğrenci modülü manuel yüklemeye çalışsa bile sistem yüklemeyi sessizce reddediyor.
  4. Klavye, fare, kamera ve ses cihazlarının kullandığı temel `usbhid` veya `snd-usb-audio` sürücülerine kesinlikle dokunulmaz, sadece flaş bellekler ve taşınabilir diskler hedeflenir.

---

# PolyOS Lab v1.6.5 - Sürüm Açıklaması

Bu sürüm, ekran yansıtma açma/kapama işlemleri sırasında öğrenci bilgisayarlarının (client) tamamen donması ve "Bağlı İstemci Bekleniyor" durumuna düşmesi sorununu çözer.

---

## 🔧 Hata Düzeltmeleri

### 1. 🥶 Ekran Yansıtma Sonrası İstemcinin (Client) Donması / Çökmesi
- **Sorun:** Öğretmen ekran yansıtmayı açtığında veya kapattığında öğrenci bilgisayarları kilitleniyor, VNC akışı donuyor ve yeniden başlatma (reboot) gibi hiçbir komuta yanıt vermiyordu.
- **Çözüm:** Go İstemcisi içerisindeki süreç yönetim (process monitoring) yapısındaki kritik bir çökme (panic) çözüldü. Ekran yansıtma süreçleri başlatılırken zaten arka planda beklenen süreçlere bir kez daha eşzamanlı olarak `Wait()` çağrısı yapıldığı için Go çalışma zamanı "panic: exec: Wait was already called" hatası verip tüm client servisini öldürüyordu. Çakışan bekleme (`Wait()`) çağrıları koddaki `startScreenShareViewer` ve `stopScreenShareViewer` fonksiyonlarından temizlendi. Artık client işlemleri kapatırken çökmeden, sorunsuz şekilde süreçleri temizleyebiliyor.

### 2. 🚦 Öğretmen Panelinin (Sunucunun) İsteklere Yanıt Vermemesi (Kilitlenme)
- **Sorun:** Ekran yansıtma esnasında istemcilerin donduğunu fark edip panelden "Kapat" veya "Yeniden Başlat" tuşlarına basıldığında, öğretmen paneli hiçbir komutu işlemiyor, sunucu arka planda tamamen donuyordu.
- **Çözüm:** Çok ciddi bir *Deadlock (Ölümcül Kilitlenme)* hatası çözüldü! Öğretmen ekran paylaşırken, sunucu her kareyi (frame) tüm istemcilere gönderirken global sunucu kilidini (`mutex.Lock()`) açık tutuyordu. Öğrencilerden biri aniden bağlantıyı koparırsa veya ağ yavaşlarsa o kare gönderilemiyor, bu esnada global kilit serbest kalmadığı için sunucuya gelen **hiçbir HTTP isteği veya mesajı** işlenemiyordu. Artık ağ iletişimi yapılırken (yayın, yansıtma, dosya gönderimi vb.) global kilit açık tutulmuyor. Sunucu donma sorunu tamamen ortadan kaldırıldı.

