---
type: Runbook
title: High latency or error rate
description: First response to a latency or 5xx alert on a storefront service.
tags: [runbook, latency, errors, triage]
generated: { by: "human:ops-team", at: "2026-11-05T10:00:00Z" }
verified:
  - { by: "human:ops-team", at: "2026-11-20T09:00:00Z" }
---

# Steps

1. Read the service's page for its SLO and dependencies.
2. Get the service's current metrics to confirm the alert and its size.
3. List the service's deploys. A deploy in the 30 minutes before the alert
   is the first suspect.
4. Search the service's logs for the most frequent errors.
5. Decide:
   * The errors started with a deploy and the logs point at a change in it:
     roll the deploy back. Follow [Rolling back a deploy](rollback.md).
   * The errors come from a dependency: follow
     [Dependency outage](dependency-outage.md). Do not roll back a service
     whose own deploys are not involved.
   * Neither: page the owning team with what you found.
6. After acting, get the metrics again and say whether they recovered.
