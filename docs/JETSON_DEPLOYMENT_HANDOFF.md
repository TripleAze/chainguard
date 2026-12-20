# Jetson deployment handoff — 2026-12-20

## Verified
- The pinned PostgreSQL image pulled as `linux/arm64` and started as PostgreSQL 19.0 on Jetson. In an isolated Docker container, `pgcrypto` worked and a test row survived a restart.
- At commit `fb18b772`, `TestPostgresIntegration` passed against the isolated PostgreSQL instance on Jetson. It covered both migrations, concurrent startup, rejection of a modified migration, and OAuth transaction expiry and one-time use.
- Traefik's scheduler conflict came from duplicate host ports in the live Deployment. Helm's rendered manifest had neither host-port override. Only the live duplicate settings were removed; the K3s LoadBalancer was left in place. The Traefik rollout succeeded and the Service had an endpoint. Do not repeat the patch unless the drift recurs.

## Still open
- The Docker tests did not deploy ChainGuard or validate a K3s PVC. Test the same pinned database image on AMD64 and rehearse K3s backup and restore.
- Review the pending GitOps, policy, and release changes separately before staging. Verify the effective admission and approval gates and the intended ingress path before a production rollout.
- The next deployment step is isolated staging. This handoff makes no changes to workloads, workflows, or release settings.
