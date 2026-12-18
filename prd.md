# Perumahan
https://github.com/felinonino500-maker/felino-mod
**Nama Produk:** Aplikasi Manajemen Developer Perumahan (House Sales & Admin)  
**Versi:** 1.0
**Tanggal:** 18 Desember 2026  
**Status:** Draft Siap Implementasi

---

## 1. Latar Belakang & Tujuan
Developer perumahan mengelola beberapa area/cluster perumahan dan membutuhkan satu platform terpadu untuk:
1. Menampilkan lokasi dan batas area perumahan secara visual melalui peta interaktif (**Leaflet.js**).
2. Memudahkan **Sales** mempresentasikan katalog rumah beserta foto dan denah kepada calon pembeli (termasuk saat koneksi internet tidak stabil melalui **PWA offline-first**).
3. Mencatat transaksi awal beserta uang DP (*Down Payment*) dengan aman dan bebas *double booking*.
4. Memungkinkan **Admin Kantor** memonitor transaksi, memverifikasi DP, mengelola pembayaran lanjutan (cicilan/KPR/pelunasan), serta menerbitkan **laporan penjualan mingguan dan bulanan**.

---

## 2. Peran Pengguna (User Roles)
| Peran | Deskripsi | Hak Akses Utama |
| :--- | :--- | :--- |
| **Customer / Publik** | Calon pembeli | Melihat peta Leaflet area perumahan, membuka galeri foto & denah rumah, melihat status ketersediaan unit (`available`, `booked`, `sold`). |
| **Sales (Online/Lapangan)** | Tenaga penjual | Menggunakan PWA (online/offline), melihat katalog & harga, input data customer + transaksi DP + bukti transfer, sinkronisasi antrean offline, memantau status verifikasi transaksi pribadi. |
| **Admin Kantor** | Staf back-office | Verifikasi DP, kelola jadwal & riwayat pembayaran lanjutan, kelola data master area (GeoJSON) dan unit (foto/denah), cetak/ekspor laporan penjualan mingguan & bulanan. |

---

## 3. Ruang Lingkup Fitur (Functional Requirements)

### 3.1 Peta Interaktif & Katalog Visual (Leaflet.js)
- Menampilkan seluruh area/cluster perumahan dalam bentuk *polygon/multipolygon* GeoJSON atau *marker* pada peta **Leaflet.js**.
- Saat pengguna mengklik sebuah area perumahan, sistem membuka *drawer*/modal detail yang menampilkan:
  - Nama, alamat, deskripsi, dan gambar sampul area.
  - Jumlah unit tersedia (`available_units`).
  - Daftar tipe/unit rumah lengkap dengan spesifikasi (luas tanah/bangunan, kamar tidur/mandi), harga, status ketersediaan, **galeri foto rumah**, dan **denah rumah**.

### 3.2 Aplikasi Sales Berbasis PWA (Offline-First & Sync)
- **Installable PWA:** Dilengkapi `manifest.webmanifest` dan Service Worker (`sw.js`).
- **Strategi Caching:**
  - *Cache-first* untuk *tile* peta OpenStreetMap dan gambar foto/denah rumah.
  - *Network-first with cache fallback* untuk halaman `/sales` dan snapshot katalog (`/api/sales/catalog`).
- **Antrean Offline (IndexedDB):**
  - Saat offline, data customer dan transaksi DP disimpan ke *outbox* lokal dengan `client_uuid` (UUID unik) sebagai kunci idempoten.
- **Sinkronisasi Otomatis & Manual:**
  - Memicu `POST /api/sales/sync` otomatis saat event `online` terdeteksi atau lewat tombol sinkronisasi manual.
  - Mengembalikan status per item: `synced` (berhasil), `duplicates` (sudah pernah masuk), dan `conflicts` (mis. unit sudah ter-booking sales lain).

### 3.3 Manajemen Transaksi & Pembayaran Lanjutan (Admin)
- **Verifikasi DP:** Admin melihat daftar transaksi berstatus `dp_submitted`, mengecek bukti transfer DP, lalu mengubah status menjadi `approved` atau `cancel`.
- **Sinkronisasi Status Unit Otomatis:**
  - Saat transaksi masuk (`dp_submitted`, `approved`, `in_progress`), status unit otomatis menjadi `booked`.
  - Saat transaksi selesai (`completed`), status unit menjadi `sold`.
  - Saat transaksi dibatalkan (`cancel`) dan tidak ada transaksi aktif lain pada unit tersebut, status unit kembali menjadi `available`.
- **Pembayaran Lanjutan (`house_payments`):** Admin mencatat jadwal dan riwayat cicilan bertahap, sisa DP, akad KPR, atau pelunasan beserta tanggal jatuh tempo, nominal terbayar, bukti bayar, dan status (`pending`, `partial`, `paid`, `overdue`, `cancel`).

### 3.4 Pelaporan Penjualan
- **Laporan Mingguan (ISO Week):** Total transaksi, total nilai penjualan (`agreed_price`), dan total DP masuk (`dp_amount`) melalui view `house.house_report_weekly`.
- **Laporan Bulanan:** Agregasi bulanan melalui view `house.house_report_monthly`.
- **Filter & Ekspor:** Filter per periode dan per sales, dengan rencana dukungan ekspor PDF/Excel di panel admin.

---

## 4. Arsitektur Teknis & Tech Stack
| Komponen | Teknologi | Catatan Implementasi |
| :--- | :--- | :--- |
| **Backend API** | **Golang** (Chi atau Echo) | Ringan, eksplisit, cepat untuk batch sync PWA. |
| **Driver DB** | `pgx/v5` (`pgxpool`) + SQL murni / `sqlc` | Mendukung transaksi `BEGIN/COMMIT`, `FOR UPDATE`, `JSONB`, dan `UUID`. |
| **Database** | **PostgreSQL (Neon)** | Gunakan *pooled connection string* dan `context.WithTimeout` per request. |
| **Migrasi DB** | `goose` atau `golang-migrate` | Mengelola DDL schema `house`, trigger, dan index. |
| **Validasi & Auth** | `go-playground/validator` + JWT/Session | Pemisahan otorisasi `sales` vs `admin`. |
| **Frontend & Peta** | Web Responsif + **Leaflet.js** + PWA | Mendukung IndexedDB untuk outbox transaksi offline. |
| **File Storage** | Object Storage (S3/Cloudinary/R2) | Disarankan menggunakan *multipart/presigned URL* untuk foto, denah, dan bukti DP (bukan base64 besar di DB). |

---

## 5. Desain Database (Neon PostgreSQL — Schema `house`)
Seluruh tabel berada pada schema **`house`**, menggunakan prefiks **`house_`**, dan mengikuti konvensi gaya **Odoo** (`id`, `active`, `sequence`, `state`, `create_uid`, `create_date`, `write_uid`, `write_date`).

| Tabel / View | Fungsi Utama |
| :--- | :--- |
| `house.house_users` | Akun pengguna (`admin`, `sales`). |
| `house.house_areas` | Data area/cluster perumahan, koordinat pusat, dan `geojson` (`JSONB` + GIN index). |
| `house.house_units` | Tipe/unit rumah, harga, `floor_plan_img`, `gallery_imgs` (`JSONB`), dan `state`. |
| `house.house_customers` | Data pembeli (gaya `res.partner` Odoo: nama, NIK, telepon, email, alamat). |
| `house.house_transactions` | Transaksi penjualan & DP, `client_uuid` (unique index untuk idempotency), dan `synced_at`. |
| `house.house_payments` | Jadwal & riwayat pembayaran lanjutan yang dikelola admin kantor. |
| `house.house_report_weekly` | View agregasi laporan penjualan per minggu. |
| `house.house_report_monthly` | View agregasi laporan penjualan per bulan. |

**Trigger Database Wajib:**
1. `house.fn_house_set_write_date()` — memperbarui `write_date` otomatis pada setiap `UPDATE`.
2. `house.fn_house_sync_unit_state()` — mengunci baris unit (`FOR UPDATE`), mencegah *double booking*, dan menyinkronkan status `house.house_units.state` saat `INSERT`/`UPDATE` pada `house.house_transactions`.

---

## 6. Spesifikasi Endpoint API Inti
| Method & Path | Aktor | Fungsi |
| :--- | :--- | :--- |
| `GET /api/leaflet/areas` | Publik / Sales | Mengembalikan GeoJSON `FeatureCollection` area beserta daftar unit, foto, dan denah. |
| `GET /api/sales/catalog?since=` | Sales | Snapshot area & unit (mendukung *incremental sync* dengan parameter `since`). |
| `GET /api/sales/transactions?sales_id=&since=` | Sales | Mengambil daftar transaksi & status verifikasi DP milik sales. |
| `POST /api/sales/transactions` | Sales | Input 1 transaksi DP baru (dalam transaksi DB `BEGIN/COMMIT`). |
| `POST /api/sales/sync` | Sales | Batch sync antrean offline (`client_uuid` idempotent) mengembalikan `synced`, `duplicates`, `conflicts`. |
| `PATCH /api/admin/transactions/:id/verify` | Admin | Verifikasi/approval atau pembatalan transaksi DP. |
| `POST /api/admin/payments` | Admin | Pencatatan jadwal dan pembayaran lanjutan customer. |
| `GET /api/admin/reports/weekly` | Admin | Data laporan penjualan mingguan. |
| `GET /api/admin/reports/monthly` | Admin | Data laporan penjualan bulanan. |

---

## 7. Kebutuhan Non-Fungsional (NFR)
1. **Keamanan & Konsistensi Transaksi:** Pencegahan *double booking* wajib dijaga di level database (`FOR UPDATE` dalam transaksi SQL) dan idempotency via `client_uuid`.
2. **Keandalan Offline:** Aplikasi sales tetap dapat menampilkan peta yang pernah dimuat, foto/denah rumah, dan menyimpan input transaksi DP saat tidak ada jaringan.
3. **Performa:** Index tersedia pada `(area_id, state)`, `(transaction_date, state)`, `(sales_id, transaction_date)`, `(transaction_id, due_date, state)`, dan GIN index pada `geojson`.
4. **Responsivitas:** Antarmuka sales dioptimalkan untuk perangkat *mobile* (layar kecil di lapangan).

---

## 8. Rencana Tahapan Pengembangan (Roadmap)
- **Fase 1 (Fondasi DB & API Peta):** Setup schema `house` di Neon, trigger otomatis, dan endpoint `GET /api/leaflet/areas` + backend Golang dasar.
- **Fase 2 (PWA Sales & Sync):** Implementasi halaman `/sales`, Service Worker, IndexedDB outbox, dan endpoint `POST /api/sales/sync`.
- **Fase 3 (Back-Office Admin):** Dashboard verifikasi DP, manajemen data master area/unit, dan modul pembayaran lanjutan (`house_payments`).
- **Fase 4 (Laporan & Finalisasi):** Laporan mingguan/bulanan (view + ekspor PDF/Excel), upload file ke object storage, dan pengujian beban/konflik *offline sync*.