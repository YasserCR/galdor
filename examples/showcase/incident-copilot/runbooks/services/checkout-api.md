---
type: Service
title: checkout-api
description: Takes orders from the storefront and charges customers through payments-gateway.
tags: [service, checkout, tier-1]
generated: { by: "human:ops-team", at: "2026-11-02T10:00:00Z" }
verified:
  - { by: "human:ops-team", at: "2026-11-20T09:00:00Z" }
---

# Overview

Owned by the checkout team. Tier 1: an outage stops all sales.

# SLO

* p99 latency under 800 ms.
* 5xx rate under 1%.

# Dependencies

* [payments-gateway](payments-gateway.md) for every charge. When it fails,
  checkout can queue charges with the `payments_fallback_queue` feature flag
  and retry them later; see [Dependency outage](../procedures/dependency-outage.md).
* Postgres (`orders` database) through a connection pool. The pool size is
  set per deploy in `DB_POOL_SIZE`; the normal value is 50.
