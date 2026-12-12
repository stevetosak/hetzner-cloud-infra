# Monitoring

kube-prometheus-stack inside the cluster, watched from outside by a
healthchecks.io heartbeat ([ADR 0011](../../docs/adr/0011-monitoring-runs-in-the-cluster-and-a-heartbeat-outside-watches-it.md)).
A pinned helm render, synced by the Application `core-monitoring`.

```
./core/monitoring/render.sh      # after a values change or a chart bump
```

The render writes `kube-prometheus-stack.yaml` and `blackbox-exporter.yaml`
(synced by ArgoCD) and `crds.yaml` (applied by `kluster services seed`,
server-side). It refuses a render that holds a helm hook or a random value.

- **Stateless.** Prometheus keeps 3 days on an `emptyDir` (4 Gi, `retentionSize`
  3 GB); Grafana has no volume. A restart or a move loses the history.
- **No node pin.** Prometheus and Alertmanager prefer different nodes.
- **Nothing in kube-system.** etcd, the scheduler, the controller manager and
  kube-proxy bind their metrics to `127.0.0.1` (kubeadm), so their scrapes are
  off. CoreDNS is scraped through kubeadm's own `kube-dns` Service.
- **No admission webhook.** Its certificate comes from helm-hook Jobs that
  selfHeal would undo; `check-rules.sh` (CI `rules-check.yml`) takes its place.
- **Rules.** The chart's rules minus the deny list in the values file
  (`defaultRules.disabled`, each with its reason; read it again on every chart
  upgrade). The custom rules are in `rules/`, each with promtool unit tests in
  `rules/tests/`: WAL archiving, CNPG health and volume fill, certificates,
  mail, container memory against its request and limit, autoscaling.
  `./core/monitoring/check-rules.sh` parses every rule and runs the tests.
- **Alerts.** Alertmanager groups them by namespace and sends `critical` and
  `warning` to the Alert Chat, with a message when they are solved. A critical
  alert has a message of its own and repeats every 4 hours, every other one
  every 12. `info` stays in Grafana. An alert with no severity goes to the
  chat, as a rule fault. The message comes from the template
  `alert-chat.message` in the values file: severity and state, what is wrong,
  what to do. So a rule's `summary` names the object and the fault, and its
  `description` says what to do; a solved alert, or a second one of the same
  name in a message, shows only the summary. Telegram refuses a message that
  is too long or not escaped, and a refused message is a lost alert, so
  `python3 -I core/monitoring/alertmanager_test.py` (CI `rules-check.yml`)
  runs `amtool` on the rendered config, its routes and its messages.
- **Autoscaling.** `monitors/vpa.yaml` scrapes the VPA updater;
  `rules/autoscaling.yaml` records each resize as an `info` alert, warns on a
  resize that failed, and pages on node memory running short, MemoryPressure,
  an eviction or a pod no node can take
  ([ADR 0014](../../docs/adr/0014-the-vertical-pod-autoscaler-sizes-the-clusters-own-workloads-and-node-memory-is-their-ceiling.md)).
  No metric holds a workload template's request, so the drift of a
  recommendation from its Git value has no alert:
  `python3 -I core/monitoring/vpa-compare.py 3d` flags it (`MEM>2x`,
  `MEM<0.5x`), with unit tests in `vpa_compare_test.py`.
- **Monitors.** `monitors/` scrapes what the chart does not know: the
  PostgreSQL instances, cert-manager, ArgoCD (a PodMonitor, so core/argocd
  needs no metrics Services) and Envoy Gateway (controller and proxies).
- **Dashboards.** Only from git; the kustomization turns each JSON into a
  ConfigMap the sidecar loads. `dashboards/home.json` is our own: the first
  page after the login, with the state tiles, one row per Node, the machine
  info, the volumes and the public hosts. A Node's name there opens
  `dashboards/node-detail.json`. That one and the ArgoCD, cert-manager, CNPG
  and Envoy Gateway dashboards are pinned upstream files: `dashboards/fetch.sh`
  downloads them and checks each sha256.
  The annotation `grafana_folder` names a dashboard's folder: Platform, Nodes,
  Monitoring, and Kubernetes for the rest of the chart's own.
  A dashboard made in the UI is lost on restart unless its JSON is exported
  into `dashboards/` and listed in the kustomization. Prune is off, so a
  dashboard removed from git stays until its ConfigMap is deleted by hand.
- **The home tiles.** Each counts faults, so 0 is good and shows as text ("All
  up"). "No data" is not good: it means the metric itself is gone. The line
  colour of each Node is fixed by name in the four graphs; a new Node gets its
  own there.
- **Node names.** The node-exporter monitor sets `instance` and `node` to the
  Node's name, not its address, so its dashboards and alerts name the Node and
  its metrics join those of kube-state-metrics and the kubelet on `node`.
- **Probes.** blackbox-exporter asks every public host from inside the
  cluster, out through Cloudflare and back. `probes/public-hosts.yaml` holds
  one Probe per expected status (a module in `blackbox-exporter-values.yaml`;
  no module follows a redirect); `PublicHostDown` (`rules/probes.yaml`) pages
  after 5 minutes. `kluster services check` fails when a host of a synced
  HTTPRoute has no target, or a target has no synced route: a new route adds
  its host here in the same change. The check reads only the job
  `public-hosts`, the job `PublicHostDown` watches.
- **Mail.** `probes/mail.yaml` (job `mail-ports`) speaks SMTP with STARTTLS
  on 25 and implicit TLS on 465 and 993 to `mail.tosak.net`, out through the
  mail load balancer and back with PROXY protocol. The modules send valid
  commands only, because Stalwart bans an address for invalid commands and
  for sessions left open too long. `rules/mail.yaml` pages on a port down,
  warns on a served certificate older than the renewal window, and on relay
  failures and delivery notices from Stalwart's counters (its PodMonitor
  lives with the mail project, beside the basic-auth Secret it reads).
- **Grafana is public** at `grafana.tosak.net` (`httproute.yaml`), behind
  Cloudflare Access and then its own login. The Access application and its
  Emails policy are made in the Cloudflare dashboard; the proxied A record by
  hand, as for every host. Its probe (module `http_access`) passes only on the
  302 to the Access login, so it fails when the gate is gone, even if Grafana
  still answers 302 to `/login`. Prometheus and Alertmanager have no route.
- **Every image pinned by digest** in the values files. A chart bump needs new
  digests: `docker buildx imagetools inspect <image>:<tag>`.
- **Grafana's admin login** is the Secret `monitoring/grafana-admin` (Secret
  Catalog), read through `admin.existingSecret`.
