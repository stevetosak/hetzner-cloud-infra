---
title: "Add a client mail domain"
description: "How a client's domain gets mailboxes on Stalwart and sends through SES: the SES identity and its sending permission, the records in the operator's Cloudflare zone, the domain in Stalwart's settings plan, the accounts, and the checks that prove it."
type: procedure
verified: 2026-12-10
---

Run this when the operator takes on a client domain. The design is
[ADR 0012](../adr/0012-mail-is-self-hosted-on-stalwart-and-sent-through-amazon-ses.md);
the order and the decisions behind it are Phase 4 of the
[email Plan](../plans/email-inboxes-on-stalwart-sending-through-ses.md).
The client's zone must be on the operator's Cloudflare account, and the
operator publishes every record by hand in the console. The steps below use
`client.example`; `alarmi.mk` was the first run, on 2026-12-10.

Every AWS command runs in `eu-central-1` with an `aws login` session, and
every one changes the account, so the operator approves each.

## Steps

1. Create the SES identity with Easy DKIM, the MAIL FROM domain, the
   bounce and complaint topic, and feedback forwarding off until the MX
   points at Stalwart:

   ```sh
   R=--region=eu-central-1
   T=arn:aws:sns:eu-central-1:<account>:mail-alerts
   aws sesv2 create-email-identity --email-identity client.example $R
   aws sesv2 put-email-identity-mail-from-attributes --email-identity client.example \
     --mail-from-domain bounce.client.example --behavior-on-mx-failure USE_DEFAULT_VALUE $R
   aws ses set-identity-notification-topic --identity client.example --notification-type Bounce --sns-topic $T $R
   aws ses set-identity-notification-topic --identity client.example --notification-type Complaint --sns-topic $T $R
   aws sesv2 put-email-identity-feedback-attributes --email-identity client.example --no-email-forwarding-enabled $R
   ```

   `aws sesv2 get-email-identity --email-identity client.example $R` prints
   the three DKIM tokens the records need.

2. Add the identity to the SES sending policy. 🔴 Without it SES refuses
   every message Stalwart relays for the domain with `554 Access denied …
   not authorized to perform 'ses:SendRawEmail'`, and the message is lost
   with a failure notice to the sender. The SMTP users sit in the IAM group
   `AWSSESSendingGroupDoNotRename`, whose inline policy
   `AmazonSesSendingAccess` names each domain; it never uses
   `identity/*`. Read the policy, add one ARN to its `Resource` list, and
   write it back whole:

   ```sh
   aws iam get-group-policy --group-name AWSSESSendingGroupDoNotRename \
     --policy-name AmazonSesSendingAccess --query PolicyDocument
   aws iam put-group-policy --group-name AWSSESSendingGroupDoNotRename \
     --policy-name AmazonSesSendingAccess --policy-document file://policy.json
   aws iam simulate-principal-policy \
     --policy-source-arn arn:aws:iam::<account>:user/ses-smtp-tosak-mail \
     --action-names ses:SendRawEmail \
     --resource-arns arn:aws:ses:eu-central-1:<account>:identity/client.example \
     --query 'EvaluationResults[0].EvalDecision'
   ```

   The simulation must print `allowed`.

3. Publish the records that do not deliver mail yet, in the client's zone:
   rows 3 to 8, 13 and 14 of the record list in the email Plan. Each DKIM
   CNAME is `<token>._domainkey` to `<token>.dkim.amazonses.com` and must be
   **DNS only**: Cloudflare proxies a new CNAME by default, and SES cannot
   read a proxied one. The DMARC record starts as
   `v=DMARC1; p=none; rua=mailto:dmarc@client.example`. The SRV records,
   `_imaps._tcp` to `0 1 993 mail.tosak.net` and `_submissions._tcp` to
   `0 1 465 mail.tosak.net`, let a mail app find the servers from the address
   alone. Give the operator each value in its own code block: a value in a
   table row cannot be copied cleanly from the terminal.

4. Add the domain to Stalwart's settings plan, never in the web UI: a
   domain made in the UI is lost when the data store is rebuilt, and the UI
   may default its DKIM, DNS or certificate management to automatic. In
   `projects/mail/stalwart/manifests/base/config/settings.ndjson`, the
   `Domain` upsert gets one more entry beside `tosak`:

   ```json
   "client":{"name":"client.example","dkimManagement":{"@type":"Manual"},"dnsManagement":{"@type":"Manual"},"certificateManagement":{"@type":"Manual"}}
   ```

   The merge restarts the Stalwart pod once, about twenty seconds without
   mail. The init container's log must say `upserted Domain` and
   `0 failed`:

   ```sh
   kubectl -n mail logs deploy/stalwart -c apply-settings | grep -E 'Domain|Done:'
   ```

5. The operator creates the accounts in the web UI at `mail-admin.tosak.net`
   and adds `dmarc@client.example` as an alias on the account
   `dmarc@tosak.net`, so the aggregate reports reach the operator rather than
   the client. A mailbox owner gets a strong random password, handed over
   through an expiring link or in person and not kept afterwards: the owner
   cannot reach Stalwart's own pages behind Cloudflare Access, and a stolen
   password could send spam through the SES account every domain shares. An
   application's login keeps its password in Bitwarden, because its Secret
   needs it.

6. Publish the MX, `client.example MX 10 mail.tosak.net`, only after the
   alias exists: from then on outside servers send reports to `dmarc@`. Then
   turn feedback forwarding on, so a bounce reaches the sender's own
   mailbox:

   ```sh
   aws sesv2 put-email-identity-feedback-attributes --email-identity client.example --email-forwarding-enabled $R
   ```

An application inside the cluster sends as its own account through
`smtp.tosak.net:465` with implicit TLS; a mail app outside uses
`mail.tosak.net` on 993 and 465. `smtp.tosak.net` holds a ClusterIP and is
unreachable from outside.

## How to know it worked

The DNS check script reads every record from each of the zone's
authoritative nameservers, and the SES identity's status:

```sh
python3 -I projects/mail/dns_check.py client.example
```

It must print `10 of 10 checks pass`. Then one round trip with an outside
mailbox proves the rest: a message from Gmail reaches the account's Inbox,
and the reply from the account shows `spf=pass`, `dkim=pass
header.i=@client.example` and `dmarc=pass` in Gmail's "Show original". The
Gmail mobile app can add the account over IMAP; the Gmail website no longer
adds third-party accounts. For `alarmi.mk` on 2026-12-10 the script passed
10 of 10, and the reply of 10:55:47 UTC passed all three in Gmail's
`Authentication-Results`.
