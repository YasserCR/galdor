---
type: Service
title: payments-gateway
description: Card payments for every storefront service, run by the payments team.
tags: [service, payments, tier-1, external-team]
generated: { by: "human:ops-team", at: "2026-11-02T10:00:00Z" }
verified:
  - { by: "human:payments-team", at: "2026-11-18T09:00:00Z" }
---

# Overview

Owned and operated by the payments team. Storefront on-call does not deploy,
roll back or restart it. When it fails, page the payments team and protect
the storefront side; see [Dependency outage](../procedures/dependency-outage.md).
