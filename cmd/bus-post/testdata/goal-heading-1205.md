# Team A status

## GOAL (2026-12-05, full send; owner: "build it end to end, only the outside service may be simulated")
Goal: version 1 as a real product: the first side keeps its records here; the second side asks
who owes what, pays and reports it; the first side gets signed webhooks;
staff onboard both sides; runs as containers. Built and tested locally; not deployed yet.
- [x] M1 core: data model, record states, audit chain, outbox · 12200b0, 20 db tests
- [x] M2 first side: sessions + CSRF + roles, signed API, records, CSV import, webhooks via outbox ·
      cf5ecca, 16 http tests, 4 planted bugs caught
- [x] M3 second side: signed API, simulator, webhook receiver, tracing, demo script · dc8aefb, e2e passes
- [x] M4 dashboard UI round 1 (mock mode) · 88a0ef7
- [x] M5 staff back office API: staff users (2FA required), create and suspend, first admin invite,
      keys, global audit view · this commit, tests below
- [x] M6 payout account: propose, second-person approval, waiting period, verification recorded by
      staff, then shown to the second side · this commit
- [x] M7 users: invite link, roles, disable, change password (sessions revoked), 2FA · this commit
- [x] M8 lifecycle + ops: expiry job, api / worker split, /readyz, Dockerfile (non-root),
      K8s manifests (not applied), CI workflow file · 2eba13e
- [x] M9 UI round 2: staff console + users/2FA/payout screens; browser check of every page (real API,
      phone width, contrast measured) · d357255, 9f427e6
- [x] M10 final deep review (review 5: its P1 fixed, re-review of the fix: no P1), live e2e 2 passed,
      merged into main locally (fast-forward) · 71c4164
Done: 100% (milestones: 10 of 10)
Next: deploy once the domain is ready; meanwhile the follow-ups
  listed under review 5.
Needs owner: the domain (owner, 2026-12-05: bought, the registrar should finish about 2026-12-06)
