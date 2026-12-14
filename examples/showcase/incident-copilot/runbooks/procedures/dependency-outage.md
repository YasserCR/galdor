---
type: Runbook
title: Dependency outage
description: When the failing piece belongs to another team.
tags: [runbook, dependency, outage, feature-flag]
generated: { by: "human:ops-team", at: "2026-11-05T10:00:00Z" }
verified:
  - { by: "human:ops-team", at: "2026-11-20T09:00:00Z" }
---

# Steps

1. Confirm the dependency is failing: its own metrics, or errors naming it
   in your service's logs.
2. Page the team that owns it.
3. Protect your service. For checkout-api, turn on the
   `payments_fallback_queue` flag: orders are accepted and their charges are
   retried when payments-gateway recovers. Changing a flag needs a person's
   approval.
4. Do not roll back your own service: its deploys are not the cause.
