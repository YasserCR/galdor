---
type: Runbook
title: Rolling back a deploy
description: When a rollback is right and how to ask for one.
tags: [runbook, rollback, deploy, approval]
generated: { by: "human:ops-team", at: "2026-11-05T10:00:00Z" }
verified:
  - { by: "human:ops-team", at: "2026-11-20T09:00:00Z" }
---

# When

Roll back when the alert started within 30 minutes after a deploy and the
logs or the deploy's change point at it.

# How

Roll back to the version deployed before the suspect one. Every rollback
needs a person's approval; the request must name the service, the target
version and the evidence.

# If the rollback is denied

Do not try another write action in its place. Report what you found, the
mitigation that was denied, and hand the incident to the owning team.
