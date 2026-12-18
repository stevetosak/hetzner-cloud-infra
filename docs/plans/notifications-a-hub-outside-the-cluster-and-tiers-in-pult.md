---
title: "Notifications: a hub outside the cluster, and tiers in Pult"
description: "Why cluster notifications move from Telegram to a Panel of their own in Pult, what the three tiers hold and what may ring at night, and the steps that build the hub and move each sender to it."
type: plan
status: active
topics: [monitoring, ci, secrets]
---

Everything the cluster reports today arrives in two Telegram chats. The Alert
Chat of
[ADR 0011](../adr/0011-monitoring-runs-in-the-cluster-and-a-heartbeat-outside-watches-it.md)
was meant to carry only what must be acted on, but it mixes that with what is
only good to know: of the 39 alerts that started and were routed to it in the
three days to 2026-12-12 19:24 UTC, 29 were notices of a routine resize
(counted from `ALERTS{alertstate="firing"}` in the Prometheus API). A critical
alert looks and sounds like all the others, so it is easy to miss. A chat also
keeps no state. It shows messages, not which problems are still open.

On 2026-12-12 the operator decided to move these notifications to
[Pult](https://github.com/stevetosak/pult), the operator's own phone app. They
get a Panel of their own there, not a part of the Machines Panel
([pult ADR 0006](https://github.com/stevetosak/pult/blob/master/docs/adr/0006-the-app-is-a-host-of-panels-with-own-code-wiring-and-the-tosak-theme.md)).
It shows problems that are open, confirmed or solved, and each problem has a
tier that decides how loud it is. A change outside this Plan makes the Alert
Chat quieter at once; the chat stays in use until the last part below.

## Design

| Tier | How it arrives | What is in it |
|---|---|---|
| Alarm | Loud, through Do Not Disturb, and again until the operator confirms it in Pult | A Worker lost; a public site, mail or the database down; the cluster silent |
| Action | A normal notification, silent at night | A certificate not renewed, mail not delivered, a backup late |
| Info | No notification, only the list in Pult | Deploys, resizes by the Vertical Pod Autoscaler, memory warnings |

**At night only a public site, mail, the database or the whole cluster being
down may ring.** A lost best-effort Worker is an Alarm in the day only, because
no public site runs on one.

A hub stands between the senders and the phone. It receives every message,
sets the tier, keeps the list of problems, repeats an Alarm and sends the
push. It runs as a Cloudflare Worker with a D1 database, outside the cluster,
because a hub inside could not report that the cluster is down. The push goes
over Firebase Cloud Messaging (FCM). A direct connection over the VPN was
ruled out, because the phone's system stops the VPN client when the recent
apps are cleared. The operator accepted what this costs in privacy: the alert
texts are stored at Cloudflare and pass through Google.

Telegram stays as the backup, for Alarms only, and healthchecks.io stays the
dead-man's switch. ADR 0011 refused a Cloudflare Worker for that second job,
because the last line of watching would then be code written and kept here.
That still holds: the hub is not the last line, and healthchecks.io watches it
like any other sender.

The work is split by repository. This one holds the hub, the tiers and the
senders. The repository `pult` holds the Panel, the notification channels on
the phone and the receipts, under its own Plan.

All of it is expected to fit plans that cost nothing. The limits were read at
their source on 2026-12-12:

| Service | Free limit |
|---|---|
| [Workers](https://developers.cloudflare.com/workers/platform/limits/) | 100,000 requests a day; 10 ms of CPU time, 50 subrequests and 50 D1 queries for each run; 5 Cron Triggers per account |
| [D1](https://developers.cloudflare.com/d1/platform/pricing/) | 5 million rows read and 100,000 rows written a day; 500 MB per database, 5 GB per account; 7 days of point-in-time recovery |
| [FCM](https://firebase.google.com/pricing) | No cost, with no payment method on the Spark plan |
| [healthchecks.io](https://healthchecks.io/pricing/) | 20 checks |

A handful of alerts a day is far below the daily limits, which the hub shares
with anything else in the same Cloudflare account. Past a daily limit
Cloudflare answers with an error and sends no bill, so a loop in a sender could
silence the hub but not cost money. The limit to watch is the CPU time, because
each FCM access token needs an RSA signature; that it fits in 10 ms is assumed
until the first push measures it.

## Part A: proof on the phone

The phone's system can hold back a push for an app that is closed. Had it done
so, the transport would have had to change and the hub with it, so no code for
the hub was written before this proof. The work was done in `pult`.

**FCM holds, and the design above stays.** On 2026-12-13 `pult` sent
high-priority data messages from a laptop to the debug build of the app, each
to an app proven closed. Every push arrived, started the app, and got a receipt
back:

| State of the phone | Sent | Received | Worst delay |
|---|---|---|---|
| App swiped away | 10 | 10 | 0.5 s |
| All recent apps cleared | 10 | 10 | 0.5 s |
| Locked, Do Not Disturb on | 30, 10 on each of three channels | 30 | 0.6 s |
| Asleep in deep idle, Do Not Disturb on | 10 | 10 | 1.4 s |

The only phone setting it needs is the permission to show notifications. An
alarm channel sounds through Do Not Disturb with no further access, as long as
Do Not Disturb on the phone allows alarms.

A missing receipt does not prove a missing alert. In one push outside the table
the message arrived, but the phone ended the app to free memory before the
receipt was out.

Some states are not tested yet: the sound of an alarm out of deep idle, a whole
night, mobile data only, the battery saver, a restart with the app not opened,
the release build, and the system's pause of unused apps. Telegram therefore
keeps carrying the Alarms until `pult` has run these checks, which are part of
[its own Plan](https://github.com/stevetosak/pult/blob/master/docs/plans/notifications-a-panel-of-its-own.md).

**Done when:** `pult` reports, with the pushes sent, the pushes received and
the delay, that a push over FCM arrives with the app closed, the phone asleep
and Do Not Disturb on, and names the phone settings it needs; or reports that
it does not, and the operator has chosen another transport.

- [x] Wait for the proof from `pult`, record its result here, and confirm or
      change the design above: FCM holds, and the design stays.

## Part B: the hub

**Done when:** the hub runs on the free plan, deployed from CI; every alert
rule has a tier and CI refuses one that has none; a test alert from
Alertmanager and a failed test check at healthchecks.io each become one problem
with the right tier; a test Alarm reaches the phone, repeats until it is
confirmed, and keeps the night rule; and Telegram reports the hub when it is
stopped.

- [ ] Decide the hub in a grill with the operator and record it as a Decision
      page that amends ADR 0011: what moves off Telegram; why a Cloudflare
      Worker with D1 and not a Service in the cluster; why FCM and not ntfy or
      a connection of its own; the model of a problem that is open, confirmed
      or solved; the login of each sender and of the app; how long the list is
      kept; the API that `pult` reads; and the open questions below.
- [ ] The tiers as a file in git, with the night rule beside them and a test
      that every alert rule has a tier, both the chart's rules and those in
      [`core/monitoring/rules`](../../core/monitoring/rules).
- [ ] The Worker and its D1 database, deployed from CI, with every Secret it
      needs in the Secret Catalog.
- [ ] The intake for Alertmanager and healthchecks.io: each sender logs in, and
      a repeated or solved message changes its problem instead of adding one.
- [ ] The API for `pult`: the list, the confirmation, the receipt and the
      phone's device token.
- [ ] The push over FCM, the repeat of an Alarm until it is confirmed, and the
      night rule; the CPU time of a run measured against the 10 ms.
- [ ] A watch on the hub itself: its scheduled run pings its own healthchecks.io
      check, which reports to Telegram directly.

## Part C: the way back to Telegram

A push can be lost with no error on the sending side, so the hub counts an
Alarm as delivered only when the app has sent a receipt for it.

**Done when:** an Alarm sent while the phone is offline arrives in the Alert
Chat within the time the Decision page sets, an Alarm with a receipt does not,
and a stopped hub is seen in the Alert Chat through healthchecks.io alone.

- [ ] The hub sends an Alarm to the Alert Chat when no receipt came within some
      minutes.
- [ ] healthchecks.io keeps its own direct path to Telegram, proven with the hub
      stopped.

## Part D: the senders move one by one

This part starts once the Panel is on the operator's phone. Each sender first
writes to the hub and to Telegram; its Telegram path goes only after the hub
has shown the same messages, so a fault in the hub loses nothing.

**Done when:** all five senders write to the hub, each was compared with its
Telegram messages first, and none but healthchecks.io writes to Telegram
itself.

- [ ] Alertmanager, with the `info` alerts it drops today. The Rehearsal Cut
      removes the link to the hub as it removes the one to Telegram, and the
      Watchdog keeps its ping to healthchecks.io.
- [ ] healthchecks.io, beside its direct path from part C.
- [ ] The deploy message of
      [`deploy-catalog.yml`](../../.github/workflows/deploy-catalog.yml).
- [ ] The outside watcher,
      [`recoverability-watch.yml`](../../.github/workflows/recoverability-watch.yml).
- [ ] The Restore Drill in [`core/pg-drill`](../../core/pg-drill/README.md).

## Part E: Telegram carries Alarms only

**Done when:** the Alert Chat gets Alarms only and the deploy chat gets
nothing, and a real Alarm has rung on the phone, repeated and stopped when the
operator confirmed it.

- [ ] Prove it with a real Alarm: in the day, the operator pulls the network
      link of a best-effort Worker. The Alarm rings, repeats, stops when it is
      confirmed, and the problem shows as solved once the Worker is back.
- [ ] Remove the Telegram Secrets that no sender reads any more, and bring the
      glossary, the monitoring README and the runbooks in line.

## Open questions

The grill of part B answers these:

- Which hours are the night, and what happens in the morning to an Alarm that
  the night rule held back.
- How often an Alarm repeats, and after how many minutes without a receipt it
  goes to Telegram.
- What happens to an alert that is sent while the hub is down. healthchecks.io
  reports the dead hub, but not the alerts it missed; that Alertmanager sends
  them again once the hub is back is assumed, not proven.
- Which healthchecks.io checks keep the direct path. The silent cluster and the
  dead hub are Alarms, but a fault that the outside watcher finds is mostly an
  Action, and the Alert Chat is to carry Alarms only.

## Not in this Plan

The bounce and complaint notices of Amazon SES, which arrive as raw JSON by
mail, could become one more sender later. So could the step from reading to
acting, where a problem in Pult offers the command that repairs it (a Pult
Action, not the tier of that name). Both wait until the hub has proven itself.
