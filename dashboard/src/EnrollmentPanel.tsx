import { useState, useEffect, useCallback } from 'react';

// Onaylı kayıt (enrollment) paneli — Faz 1.
// Kendi içinde kapalı, inline stilli bileşen: mevcut dashboard tasarımını etkilemez.
// - Kurulum modu açıkken kalıcı bilgi bandı gösterir (istekle kapatılabilir).
// - Onay bekleyen cihazları listeler (Onayla / Reddet).
// - Kayıtlı cihazları gösterir ve kaydı silme (revoke) sağlar.

const isDev = process.env.NODE_ENV === "development";
const HOST = isDev ? "${HOST}" : window.location.host;
const API = `http://${HOST}`;

interface Pending {
  uuid: string;
  hostname: string;
  mac: string;
  ip: string;
  seenAt: string;
}

interface Enrolled {
  uuid: string;
  hostname: string;
  mac: string;
  approvedAt: string;
}

export default function EnrollmentPanel() {
  const [setupMode, setSetupMode] = useState(false);
  const [pending, setPending] = useState<Pending[]>([]);
  const [enrolled, setEnrolled] = useState<Enrolled[]>([]);
  const [showEnrolled, setShowEnrolled] = useState(false);
  const [busy, setBusy] = useState<string | null>(null);
  const [err, setErr] = useState<string | null>(null);

  const refresh = useCallback(async () => {
    try {
      const r = await fetch(`${API}/api/enroll/pending`);
      if (r.ok) {
        const d = await r.json();
        setSetupMode(!!d.setupMode);
        setPending(Array.isArray(d.pending) ? d.pending : []);
      }
      const r2 = await fetch(`${API}/api/enroll/list`);
      if (r2.ok) setEnrolled(await r2.json());
    } catch {
      /* sunucu erişilemez, sessiz geç */
    }
  }, []);

  useEffect(() => {
    refresh();
    const id = setInterval(refresh, 3000);
    return () => clearInterval(id);
  }, [refresh]);

  const post = async (path: string, body: object, key: string) => {
    setBusy(key);
    setErr(null);
    try {
      const res = await fetch(`${API}${path}`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(body),
      });
      if (!res.ok) {
        // 404 = büyük ihtimalle eski sunucu sürümü çalışıyor (enrollment uçları yok)
        setErr(
          res.status === 404
            ? 'İşlem başarısız: çalışan PolyOS sunucusu bu özelliği desteklemiyor. Güncel (v1.7.1) sunucuyu çalıştırın.'
            : `İşlem başarısız (HTTP ${res.status}).`
        );
        return;
      }
      await refresh();
    } catch {
      setErr('Sunucuya ulaşılamadı. PolyOS sunucusunun çalıştığından emin olun (${HOST}).');
    } finally {
      setBusy(null);
    }
  };

  const toggleSetup = (enabled: boolean) =>
    post('/api/enroll/setup-mode', { enabled }, 'setup');
  const approve = (uuid: string) => post('/api/enroll/approve', { uuid }, 'a-' + uuid);
  const reject = (uuid: string) => post('/api/enroll/reject', { uuid }, 'r-' + uuid);
  const revoke = (uuid: string) => {
    if (confirm('Bu cihazın kaydı silinsin mi? Cihaz yeniden onay isteyecek.')) {
      post('/api/enroll/revoke', { uuid }, 'v-' + uuid);
    }
  };

  const hasContent = setupMode || pending.length > 0;
  if (!hasContent && !showEnrolled) {
    // Sessiz durum: küçük bir "Cihaz Kayıtları" tetikleyicisi
    return (
      <div style={{ marginBottom: 16 }}>
        <button onClick={() => setShowEnrolled(true)} style={linkBtn}>
          🖥️ Cihaz Kayıtları ({enrolled.length})
        </button>
      </div>
    );
  }

  return (
    <div style={{ marginBottom: 20 }}>
      {/* Hata bildirimi (sessiz no-op yerine görünür uyarı) */}
      {err && (
        <div style={{ ...banner, background: '#fef2f2', border: '1px solid #fca5a5', color: '#991b1b', fontSize: 13 }}>
          <span>⚠️ {err}</span>
          <button onClick={() => setErr(null)} style={{ ...btn, background: '#ef4444' }}>Tamam</button>
        </div>
      )}
      {/* Kurulum modu bandı */}
      {setupMode ? (
        <div style={{ ...banner, background: 'linear-gradient(135deg,#fff7ed,#ffedd5)', border: '1px solid #fdba74' }}>
          <div style={{ display: 'flex', alignItems: 'center', gap: 12 }}>
            <span style={{ fontSize: 22 }}>⚙️</span>
            <div>
              <div style={{ fontWeight: 700, color: '#9a3412' }}>Kurulum Modu Açık</div>
              <div style={{ fontSize: 13, color: '#c2410c' }}>
                Yeni cihazlar <b>otomatik onaylanıyor</b>. Kurulum bitince kapatın.
              </div>
            </div>
          </div>
          <button onClick={() => toggleSetup(false)} disabled={busy === 'setup'} style={{ ...btn, background: '#ea580c' }}>
            Kurulum Modunu Kapat
          </button>
        </div>
      ) : (
        (pending.length > 0 || showEnrolled) && (
          <div style={{ ...banner, background: '#f8fafc', border: '1px solid #e2e8f0' }}>
            <div style={{ fontSize: 13, color: '#475569' }}>
              Çok sayıda cihaz kuruyorsanız her birini tek tek onaylamamak için kurulum modunu açabilirsiniz.
            </div>
            <button onClick={() => toggleSetup(true)} disabled={busy === 'setup'} style={{ ...btn, background: '#0ea5e9' }}>
              Kurulum Modunu Aç
            </button>
          </div>
        )
      )}

      {/* Onay bekleyen cihazlar */}
      {pending.length > 0 && (
        <div style={card}>
          <div style={cardTitle}>🔔 Onay Bekleyen Cihazlar ({pending.length})</div>
          {pending.map((p) => (
            <div key={p.uuid} style={row}>
              <div>
                <div style={{ fontWeight: 600 }}>{p.hostname || 'Bilinmeyen'}</div>
                <div style={sub}>{p.ip} · {p.mac}</div>
              </div>
              <div style={{ display: 'flex', gap: 8 }}>
                <button onClick={() => approve(p.uuid)} disabled={busy === 'a-' + p.uuid} style={{ ...btn, background: '#16a34a' }}>
                  Onayla
                </button>
                <button onClick={() => reject(p.uuid)} disabled={busy === 'r-' + p.uuid} style={{ ...btn, background: '#64748b' }}>
                  Reddet
                </button>
              </div>
            </div>
          ))}
        </div>
      )}

      {/* Kayıtlı cihazlar (revoke) */}
      <div style={{ marginTop: 8 }}>
        <button onClick={() => setShowEnrolled((v) => !v)} style={linkBtn}>
          🖥️ Kayıtlı Cihazlar ({enrolled.length}) {showEnrolled ? '▲' : '▼'}
        </button>
        {showEnrolled && (
          <div style={card}>
            {enrolled.length === 0 && <div style={sub}>Henüz kayıtlı cihaz yok.</div>}
            {enrolled.map((e) => (
              <div key={e.uuid} style={row}>
                <div>
                  <div style={{ fontWeight: 600 }}>{e.hostname || 'Bilinmeyen'}</div>
                  <div style={sub}>{e.mac}</div>
                </div>
                <button onClick={() => revoke(e.uuid)} disabled={busy === 'v-' + e.uuid} style={{ ...btn, background: '#dc2626' }}>
                  Kaydı Sil
                </button>
              </div>
            ))}
          </div>
        )}
      </div>
    </div>
  );
}

const banner: React.CSSProperties = {
  borderRadius: 12,
  padding: 16,
  marginBottom: 12,
  display: 'flex',
  alignItems: 'center',
  justifyContent: 'space-between',
  gap: 12,
};
const card: React.CSSProperties = {
  background: '#fff',
  border: '1px solid #e2e8f0',
  borderRadius: 12,
  padding: 12,
  marginTop: 8,
};
const cardTitle: React.CSSProperties = { fontWeight: 700, marginBottom: 8, color: '#0f172a' };
const row: React.CSSProperties = {
  display: 'flex',
  alignItems: 'center',
  justifyContent: 'space-between',
  padding: '8px 4px',
  borderBottom: '1px solid #f1f5f9',
};
const sub: React.CSSProperties = { fontSize: 12, color: '#64748b' };
const btn: React.CSSProperties = {
  color: '#fff',
  border: 'none',
  borderRadius: 8,
  padding: '6px 14px',
  fontSize: 13,
  fontWeight: 600,
  cursor: 'pointer',
};
const linkBtn: React.CSSProperties = {
  background: 'none',
  border: 'none',
  color: '#0ea5e9',
  fontSize: 13,
  fontWeight: 600,
  cursor: 'pointer',
  padding: 0,
};
