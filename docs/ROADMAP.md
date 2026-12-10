# ARVEDEPLOY Roadmap

## Phase 0 — Foundation
- Finalisasi repository, license, threat model, coding standards.
- Tetapkan supported Ubuntu versions dan dependency pinning.
- CI untuk lint, unit test, build, SBOM, vulnerability scan.

**Exit:** CI stabil; tidak ada secret di repository; keputusan arsitektur terdokumentasi.

## Phase 1 — Control plane MVP
- Auth, user, RBAC, project CRUD.
- PostgreSQL migrations.
- Dashboard status dasar.
- Systemd service dan Nginx reverse proxy.

**Exit:** dashboard berjalan dan role project-scope diuji.

## Phase 2 — GitHub integration & artifacts
- GitHub App/OAuth/credential flow.
- Webhook signature + idempotency.
- Artifact manifest, checksum, upload receiver.
- GitHub Actions reusable workflow.

**Exit:** branch terpilih menghasilkan artifact tervalidasi tanpa build di VPS.

## Phase 3 — Deployment engine
- Queue, project lock, global concurrency.
- React static dan Go binary preset.
- Health check, atomic switch, rollback.
- Deployment history dan log rotation.

**Exit:** simulasi artifact invalid, health check gagal, disk penuh, dan rollback lulus.

## Phase 4 — Domains & TLS
- Domain mapping.
- Nginx config generation aman.
- Let's Encrypt issuance dan renewal.
- Dashboard access both: IP + domain.

**Exit:** uji DNS valid, DNS salah, port tertutup, renewal, dan sertifikat kedaluwarsa.

## Phase 5 — Runtime expansion (MVP)
- ✅ Next.js runtime preset (`nextjs-node`).
- ✅ Laravel dan WordPress (FrankenPHP), toolchain otomatis, MariaDB per project.
- Go + React embedded preset.
- Docker runtime terbatas dan resource admission.

**Exit:** benchmark setiap preset di VPS 1 vCPU / 2 GB dan dokumentasikan batasnya.

## Phase 6 — Project terminal (fase lanjutan, opsional)
- Terminal Gateway dan xterm.js.
- Ticket singkat dan WebSocket Origin check.
- On-demand sandbox, resource limits, timeout, audit metadata.

**Exit:** penetration test project isolation dan uji pressure di VPS kecil.

## Phase 7 — Operations & public release
- Backup/restore.
- Upgrade/uninstall safe.
- Installer idempotent dan signed release.
- Security audit, documentation, support policy, license.

**Exit:** fresh install, upgrade, rollback, restore, dan uninstall diuji pada VPS bersih.

## Prioritas untuk VPS kecil
React static, Go, Next.js, Laravel, dan WordPress sudah tersedia. Berikutnya: benchmark per preset di VPS 1 vCPU / 2 GB, Go + React embedded, lalu Docker opsional. Terminal sandbox tetap di fase lanjutan. Jangan menambah Redis, Kubernetes, atau service pendukung lain tanpa kebutuhan terukur.
