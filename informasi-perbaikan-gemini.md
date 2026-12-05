# Informasi Perbaikan Gemini (lane Antigravity)

Dokumen ini menjelaskan kenapa request ke `ag/gemini-3.8-flash-high` (dan model
lain di lane `antigravity`) pernah dijawab `429 RESOURCE_EXHAUSTED` padahal kuota
masih ada, dan apa yang sudah diperbaiki. Tulisannya sengaja faktual: setiap
angka di sini datang dari pengukuran, bukan dugaan.

Terakhir diperbarui: 2026-11-21.

---

## 1. Gejala

Tiga gejala berbeda muncul berurutan, masing-masing menutupi penyebab berikutnya.
Kalau salah satu muncul lagi, lompat ke bagian yang cocok.

| Gejala | Arti |
|---|---|
| `429` + `"Resource has been exhausted (e.g. check quota)."` **tanpa detail** | Google menolak **bentuk** request, bukan kuota |
| `429` yang sama tapi tidak ada baris `systemInstruction moved into contents[0]` di log | fallback tidak jalan (lihat §4) |
| `499` (`client canceled request`) setelah `wait=2s` lalu `wait=4s` | caller menyerah sebelum fallback kebagian giliran (lihat §5) |

Pembeda penting: 429 kuota **asli** selalu membawa detail.

```
429 asli   : "Individual quota reached... Resets in 151h18m21s."  + QUOTA_EXHAUSTED + quotaResetDelay
429 palsu  : "Resource has been exhausted (e.g. check quota)."     + tidak ada apa pun
```

Dashboard model test (`POST /api/models/test`, 1 MSG, tanpa tool) menjawab **200**
untuk akun dan model yang sama. Itu bukan bukti kuota sehat — test itu tidak
mengirim system prompt klien, jadi tidak ada yang bisa ditolak.

---

## 2. Penyebab

Pemicunya adalah **bentuk `systemInstruction` itu sendiri**, bukan isinya yang
spesifik. Terbukti dengan menangkap payload asli (148.553 byte, `systemInstruction`
92.943 karakter, 34 tool) lalu menembakkannya **langsung ke backend**, gateway di
luar gambar:

| payload | hasil |
|---|---|
| envelope tertangkap, 148 KB | 429 |
| sama, `tools` dihapus | 429 |
| `systemInstruction` dipotong ke 51 KB | 200 |
| **`systemInstruction` dipindah ke `contents[0]`** | **200** |

Menghapus tool tidak menolong, jadi bukan tool. Memindahkan instruksi ke turn user
menyembuhkan, jadi itu obatnya.

---

## 3. Yang dilakukan gateway sekarang

Urutan untuk satu request di lane antigravity:

```mermaid
flowchart TD
    A[body OpenAI] --> B[translate ke gemini-native]
    B --> C[wrap envelope, tanpa requestType]
    C --> D{upstream}
    D -->|200| E[stream ke client]
    D -->|429 bare| F[break tanpa backoff]
    D -->|429 berkuota atau 5xx| G[retry 2s lalu 4s]
    G --> D
    F --> H[systemInstruction ke contents 0]
    H --> I[wrap ulang, kirim sekali]
    I -->|200| E
    I -->|gagal| J[429 asli diteruskan]
```

Empat keputusan:

| Komponen | Perilaku |
|---|---|
| `wrapForAntigravity` | `requestType` **tidak** dikirim; Google membucket nilainya ke kuota kecil terpisah |
| `antigravityBareQuotaRefusal` | 429 dianggap "bare" bila memuat `resource_exhausted` dan **tidak** memuat `quota_exhausted`, `rate_limit_exceeded`, `individual quota reached`, `retryinfo`, atau `reset` |
| retry loop | bare → serahkan langsung, **tanpa** menunggu |
| `MoveSystemInstructionToContents` | teks system pindah ke turn user pertama, member `systemInstruction` dihapus, field lain dipertahankan byte-per-byte |

Setelah relokasi, envelope **tetap** punya `systemInstruction` — isinya blok
identitas lane (`<identity>...Antigravity...`). Itu benar: lane selalu butuh blok
itu. Yang hilang adalah teks pemanggil, dan teks itu sekarang ada di `contents[0]`.

### Baris log yang perlu dicari

```text
systemInstruction moved into contents[0] cleared the refusal      -> berhasil, 200
systemInstruction relocation did not clear the refusal            -> dicoba, tidak menolong
antigravity transient fault, retrying the same call               -> retry in-place (bukan bare)
```

Kalau 429 muncul dan **tidak ada** salah satu baris relokasi, fallback tidak
sampai dijalankan — lihat §4 dan §5.

---

## 4. Kenapa fallback-nya pernah mati (jangan ulangi)

`ForwardGemini` membangun body dengan:

```go
geminiBody, err := translator.TranslateOpenAIToGeminiWithSession(...)
```

Tanda `:=` di dalam blok `else` membuat **variabel lokal baru** yang membayangi
variabel tingkat fungsi. Variabel luar tetap `nil`, sehingga fallback memanggil
`MoveSystemInstructionToContents(nil)` → `false` → tidak ada log, tidak ada retry.
Fallback terkirim sebagai kode mati. Perbaikannya: tugaskan ke variabel fungsi,
jangan bayangi.

Pelajaran yang berlaku umum di repo ini: **fallback tanpa test adalah kode yang
belum terbukti ada.** Sekarang ada `TestForwardGemini_MovesSystemInstructionToClearABareRefusal`
yang mengunci tiga hal: retry benar-benar dikirim, teks pemanggil tidak lagi di
`systemInstruction`, dan teks itu tiba di turn pertama.

---

## 5. Kenapa sempat jadi 499

429 bare tidak akan sembuh dengan mengulang byte yang sama. Loop lama tetap
menunggu 2s + 4s = 6 detik, sementara caller menyerah di 5,6 detik:

```text
retrying wait=2s attempt=1
retrying wait=4s attempt=2
fallback client canceled request
status=499 duration=5.6s
```

Sekarang bare 429 langsung diserahkan ke relokasi. Hasil ukur: **6,09s → 0,08s**
di test, dan 5,5s lewat gateway untuk persona 95 KB.

---

## 6. Hipotesis yang sudah diuji dan ditolak

Jangan ulangi ini; semuanya menjawab **200**:

- jumlah tool: 13, 20, 24, 28, 31, 34, 35
- panjang deskripsi tool sampai ~26 KB skema
- `reasoning_effort` medium/high, `parallel_tool_calls`, `tool_choice`
- `content` sebagai string vs array blok
- tanpa role `system` sama sekali (2 user message)
- baris identitas Hermes berdiri sendiri
- frasa `prompt injection`, `MUST use your tools`, `[OUT-OF-BAND USER MESSAGE]`
- IP pengirim: rumah vs VPS
- urutan request (rate limit) — diuji dengan urutan dibalik, batasnya tetap sama

Baris netralisasi fingerprint Hermes di `internal/translator/antigravity.go` tetap
berguna untuk kasus prompt 100 KB (probe 429 → 200), tetapi untuk kegagalan dengan
persona 90 KB, obatnya adalah relokasi, bukan netralisasi.

---

## 7. Tool calling: jalan

Diuji dua putaran lewat gateway pada `antigravity/gemini-3.8-flash-high`:

```text
turn 1: finish_reason=tool_calls, 1 call, name=get_weather
turn 2: finish_reason=stop, "The current weather in Bandung is rainy with a temperature of 24°C."
        memakai hasil tool = true
```

Catatan untuk pemanggil:

- `tool_call.id` bersifat **opaque** dan berisi sufiks privat `__ts__<thoughtSignature>`.
  Echo kembali apa adanya; gateway membuang sufiks itu sebelum ke wire. Jangan
  membuat ID sendiri, dan jangan memotongnya.
- Hasil tool dikirim sebagai pesan `role: "tool"` dengan `tool_call_id` yang sama.
- Jumlah tool yang banyak (34–35) aman; itu bukan pemicu 429.

---

## 8. Biaya dan risiko

- **Setiap request yang ditolak membayar dua panggilan upstream**: satu ditolak,
  satu dilayani. Selama persona tetap ~90 KB, itu biaya permanen.
- Latensi hasil ukur 5,5s untuk persona 95 KB — mepet dengan timeout caller 5,6s
  yang sempat membatalkan request. Kalau `499` muncul lagi sesekali, naikkan
  timeout di client, bukan di gateway; gateway sudah tidak menunggu tanpa alasan.
- **Model Claude di lane ini belum diuji** dengan persona besar
  (`claude-sonnet-4-6`, `claude-opus-4-6-thinking`). Lane-nya sama, perilakunya
  bisa berbeda.

---

## 9. Cara memverifikasi ulang

```bash
# test yang mengunci fallback (harus lulus < 1s)
go test ./internal/proxy/ -run MovesSystemInstruction -v

# paket yang tersentuh
go test ./internal/proxy/ ./internal/translator/ ./internal/handlers/chat/

# seluruh suite
go test ./...
go vet ./...
```

Untuk menguji jalur nyata: arahkan client ke gateway lokal, kirim satu request
yang membawa system prompt besar, lalu cari baris relokasi di log.

---

## 10. Pergeseran katalog model — 2026-12-04

Katalog Antigravity berubah, dan **id model yang lama sudah tidak dilayani**.
Ini penyebab kegagalan baru; bukan kuota, dan bukan User-Agent.

Diukur lewat `v1internal:fetchAvailableModels` pada 2026-12-04. Katalognya
sekarang **21 id**:

```text
gemini-2.5-flash            gemini-2.5-flash-lite     gemini-2.5-flash-thinking
gemini-3-flash              gemini-3.1-flash-image    gemini-3.1-flash-lite
gemini-3.5-flash-lite       gemini-3.8-flash-tiered
gemini-4-hydrogen-low       gemini-4-hydrogen-medium  gemini-4-hydrogen-high
gemini-4-hydrogen-xhigh     gemini-4-hydrogen-sonar
gemini-4-hydrogen-tiered-high   gemini-4-hydrogen-tiered-xhigh
tab_flash_lite_preview      tab_jump_flash_lite_preview
claude-opus-5-5-disabled    claude-sonnet-5-5-disabled
gemini-4-carbon-disabled    gemini-4-neon-disabled
```

Status per id, pada akun yang sama:

| id | hasil |
|---|---|
| `gemini-3.8-flash-tiered` | **200** |
| `gemini-3.8-flash-high` / `-medium` | 404 `NOT_FOUND` |
| `gemini-4-hydrogen-xhigh` | **200** |
| `gemini-4-hydrogen-tiered-high` | **200** |
| `gemini-4-hydrogen-high` / `-sonar` | 403 `Verify your account to continue.` |
| `gemini-2.5-flash` | 403 (id ada, akun belum terverifikasi) |
| `gemini-4-carbon-medium` | 404 |
| `gemini-3-flash` | 404 |
| `claude-sonnet-4-6` | 404 |
| `claude-opus-5-5-thinking` | 403 |
| `claude-sonnet-5-5` | 404 |

**Cara membaca hasilnya:**

- **404 `NOT_FOUND`** = id itu tidak ada lagi. Bukan salah akun.
- **403 `Verify your account to continue.`** = id itu **ada**, tapi akun belum
  terverifikasi untuknya. Gerbang eligibility, bukan id yang hilang.

### Apa artinya untuk tiap model

| model | status |
|---|---|
| **Gemini 3.8 Flash** | satu id saja: `gemini-3.8-flash-tiered`. Tier `high/medium/low` tidak lagi ada di id — ia dikirim di `generationConfig.thinkingLevel`. |
| **Gemini 4 Hydrogen** | keluarga pengganti; tier punya id sendiri. Akun belum terverifikasi dapat 403. |
| **Gemini 4 Neon** | ada di katalog tapi `-disabled`. **Belum bisa dipakai.** |
| **Gemini 4 Carbon / Argon** | 404. Pensiun. |
| **Claude** | 4.6 dihapus; 5.5 hanya muncul sebagai `-disabled`. **Tidak bertahan di lane ini.** |

### Yang diperbaiki di kode

1. `antigravityUpstreamModelIDs`: seluruh keluarga 3.8 → `gemini-3.8-flash-tiered`,
   ditambah baris Hydrogen. Ini perbaikan utamanya: sebelumnya
   `gemini-3.8-flash-high` dikirim apa adanya dan dijawab 404.
2. **Tier dialirkan dari id klien.** Setelah keluarga 3.8 runtuh jadi satu id,
   satu-satunya tempat tier bertahan adalah sufiks pada id klien (`-medium`) atau
   `reasoning_effort` di body. `AntigravityEffortTier` kini membaca sufiks id, dan
   `ForwardGemini` meneruskan tier itu ke `AntigravityThinkingFor`. Tanpa ini,
   klien yang meminta `low` diam-diam mendapat `high`.
3. **Alias diselesaikan sampai ke wire id.** `gemini-3-flash` adalah alias ke
   `gemini-3.8-flash-high`; `AntigravityUpstreamModel` kini menjalankan tabel
   sekali lagi setelah normalisasi, sehingga alias tidak pernah mengirim id mati.
4. Registry provider dan katalog web (`web/src/lib/models.ts`) ditambah Hydrogen
   dan `gemini-3.8-flash-tiered`, supaya id yang dirutekan sama dengan id yang
   ditawarkan dashboard.

### Cara mengukur ulang kapan saja

```bash
curl -s -X POST https://daily-cloudcode-pa.googleapis.com/v1internal:fetchAvailableModels \
  -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"project":"aicode-consumers"}' | jq -r '.models | keys[]'
```

Katalog ini berubah tanpa pemberitahuan. Kalau sebuah model tiba-tiba gagal,
**jalankan perintah di atas lebih dulu** sebelum menuduh kuota atau fingerprint.

---

## 11. Hydrogen: thinking config dan tier xhigh — 2026-12-05

Dua celah yang baru terlihat setelah katalog bergeser.

**Hydrogen tidak punya thinking config sama sekali.** Tabel model yang dikirim
(`antigravityShippedModels`) adalah capture Hub 2.32.1 dan tidak pernah memuat
baris Gemini 4. Akibatnya turn Hydrogen keluar **tanpa `thinkingConfig`**, jadi
tier yang dikodekan id-nya tidak bisa berpengaruh. Tujuh id Hydrogen sekarang
punya barisnya di dialek level. Diukur live:

```text
gemini-4-hydrogen-high + thinkingLevel XHIGH  -> 200
gemini-4-hydrogen-high + thinkingLevel HIGH   -> 200
gemini-3.8-flash-tiered + HIGH                -> 200
```

`MaxOutput` sengaja 0 supaya plafon bersama yang berlaku: tabel ini tidak pernah
mencapture angka output Hydrogen, dan mengarang angka adalah tebakan. `model_enum`
juga tidak diterbitkan untuknya, jadi labels bag mengosongkannya — bukan mengarang.

**Tier `xhigh` tidak terjangkau.** Tabel level melipat `xhigh` ke `high`. Itu
benar untuk keluarga yang tidak punya id xhigh, tetapi Hydrogen menerbitkan
`gemini-4-hydrogen-xhigh`. Resolusi tier kini memeriksa tier mentah lebih dulu:
kalau klien meminta xhigh dan keluarga punya baris `-xhigh`, id-nya yang membawa
tier itu, dan level di wire tetap HIGH. Keluarga tanpa baris itu tetap dilipat —
`gemini-3.8-flash` + xhigh tetap mendarat di satu id tiered.

**Yang sengaja tidak diport.** Upstream (9router `767d7aeb`) mengubah default id
bare Carbon/Argon/Hydrogen menjadi tier **high**, dan membuka `low/medium/high/max`
untuk Antigravity Claude 5.5. PanRouter — referensi perilaku repo ini — tidak
punya baris bare Gemini 4 sama sekali, jadi default itu tidak ditetapkan oleh
referensi; mengubahnya hanya atas konvensi repo sebelah adalah perubahan perilaku
yang tidak diminta. Claude 5.5 di katalog muncul sebagai `-disabled` dan menjawab
404, jadi tier-nya baris mati.

---

## 12. Port dari tiga repo — 2026-12-05

### 9router: identitas Hub dan baris OpenClaw

**Versi Hub dinaikkan ke 2.33.0.** Diukur lebih dulu di lane nyata dengan satu
model dan hanya User-Agent yang berubah:

```text
2.32.2 + label kita        -> 200
2.33.0 + label kita        -> 200
2.33.0 + label 2.32.1      -> 200
2.32.2 tanpa label         -> 200
```

Jadi versi **tidak** dicross-check dengan label. Label `cl` tetap milik capture
repo ini (`1022991777`) karena tidak ada capture 2.33.0 di sini, dan mengarang
nomor build adalah tebakan yang lalu menjadi fingerprint.

Yang **tidak** diport dari commit yang sama: bentuk UA `antigravity/hub/2.33.0
darwin/arm64`. PanRouter menyebut sufiks `darwin/arm64` itu fabrikasi — "the old
macOS-style suffix was fabricated and never sent by a real client" — dan bentuk
yang benar adalah deskriptor dalam tanda kurung yang kita pakai.

**Baris OpenClaw ditambahkan.** `You are a personal assistant running inside
OpenClaw.` → `You are a personal assistant.` Satu kelas dengan baris Hermes:
kalimat identitas itu sendiri membuat backend menjawab 429 palsu padahal kuota
ada (9router `c779db2b`).

### 9router-go: tidak ada yang diport

30 commit terakhirnya berupa `refactor(...)` — memecah berkas, tanpa perubahan
perilaku. Satu-satunya commit perilaku, `perf(access): read a key's allowlist
once per request instead of once per model`, memperbaiki bentuk yang **tidak ada
di sini**: loader allowlist kita (`effectiveAllowedModels` →
`GetAllowedModels`) dipanggil sekali per request, dengan empat call site dan
tidak satu pun di dalam loop. Memport-nya berarti menambah kode untuk masalah
yang tidak kita miliki.

### OmniRoute: tidak ada yang diport

Tiga PR yang menyentuh jalur kita sudah terpenuhi:

| PR | isi | keadaan di sini |
|---|---|---|
| #20857 | klasifikasi `gemini-4-neon/hydrogen` masuk keluarga Gemini | sudah: regex `gemini\|palm\|gemma\|imagen` menangkapnya; bug mereka (`startsWith("gemini-4") → argon`) tidak ada |
| #20979 | turn tool-result berakhir pada `functionResponse` | sudah: `moveFunctionResponsesLast` dipanggil di **kedua** cabang grouping, bukan hanya yang digabung |
| #21051 | 413 langsung untuk body melebihi batas | sudah: `internal/middleware/max_body.go` |

Dua sisanya (#20888 gerbang semaphore, #20517 ukuran kompaksi) menyentuh mesin
yang kita bangun berbeda, dan aku belum bisa memastikan ada cacat di sisi kita.
Tidak diport — memport tanpa reproduksi hanya menambah kode.

---

## 13. Long decode dan pricing Hydrogen — 2026-12-05

### Long decode

Satu request Antigravity mengembalikan paling banyak **64K token output**. Kalau
masih ada anggaran, kandidat berakhir dengan `finishReason: "CONTINUATION"` plus
`continuationToken`, dan pemanggil **wajib** mengirim ulang request yang sama
dengan token itu. SDK Google menjalankan loop ini untuk pemakainya; gateway REST
harus menjalankannya sendiri.

Aturannya (dari `open-sse/utils/geminiLongDecode.js`, decolua/9router `109e4816`),
semuanya diterapkan di `internal/proxy/antigravity_long_decode.go`:

- request **sama** setiap hop; hanya `request.continuationToken` yang berbeda;
- output parsial **tidak pernah** ditambahkan ke `contents`;
- parts semua hop digabung jadi **satu** turn model, usage dijumlahkan;
- di jalur streaming, `CONTINUATION` perantara disembunyikan supaya translator
  tidak menutup turn; checkpoint token di tengah hop dibuang (chunk-nya sudah
  terkirim); turn yang berhenti sebelum selesai ditutup sebagai `MAX_TOKENS`;
- token tidak pernah sampai ke client.

Supaya bisa dijangkau, dua hal ikut berubah: plafon output keluarga long-decode
naik ke **1M** (bukan 64K satu hop), dan `AntigravitySupportsLongDecode` membatasi
ke tujuh id Hydrogen. Request 200k ke Hydrogen kini keluar dengan 200000; request
yang sama ke 3.8 tetap dipotong ke 65536 terbitannya.

### Pricing Hydrogen

$1.50 / $7.50 per 1M (cached $0.075, reasoning $7.50, cache_creation $1.50) —
angka dari `open-sse/providers/pricing.js` (9router `109e4816`). Implicit caching
saja, jadi token cache_creation ditagih sebagai input biasa.

### Prompt-rejection recovery: ternyata sudah ada

Versi upstream dari mekanisme ini — kirim ulang prompt yang ditolak dengan teks
sistemnya dipindah ke turn user pertama, dan perlakukan 429 bare sebagai
request-scoped, bukan kuota — adalah persis yang sudah dikirim port ini di
v1.0.10/v1.0.11 (`MoveSystemInstructionToContents` + gerbang bare-refusal). Tidak
ada yang perlu diport.
