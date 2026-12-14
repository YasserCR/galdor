---
type: Service
title: search-api
description: Product search for the storefront.
tags: [service, search, tier-2]
generated: { by: "human:ops-team", at: "2026-11-02T10:00:00Z" }
verified:
  - { by: "human:ops-team", at: "2026-11-20T09:00:00Z" }
---

# Overview

Owned by the discovery team. Tier 2: when it is down, customers can still
buy from category pages.

# SLO

* p99 latency under 400 ms.
* 5xx rate under 2%.

# Dependencies

* An in-process product index, rebuilt on start. Memory use grows with the
  index; a healthy instance stays under 60% of its memory limit.
