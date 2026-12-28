# kigumi on Kubernetes

The Helm chart runs kigumi on Kubernetes, from one replica to [high availability](operations/high-availability.md). You need Kubernetes 1.29 or later, Helm 3.14 or later, and a StorageClass whose volumes a user that isn't root can write to.

```mermaid
flowchart TB
    people("People and tools"):::user --> entry("Ingress or Gateway"):::ext
    entry --> core("<b>StatefulSet</b><br/>core with sign-in,<br/>permissions, catalog and UI"):::core
    core <--> plugins("<b>Deployments</b><br/>one for each other plugin"):::plugin
    core --> disk("A volume for each replica<br/>its audit log"):::data
    core --> db("PostgreSQL<br/>yours, for more than one replica"):::ext
    plugins --> db

    classDef user fill:#0ea5e91f,stroke:#0ea5e9,stroke-width:1.5px
    classDef core fill:#3b82f62e,stroke:#3b82f6,stroke-width:2px
    classDef plugin fill:#7c3aed1f,stroke:#7c3aed,stroke-width:1.5px
    classDef data fill:#64748b1f,stroke:#64748b,stroke-width:1.5px
    classDef ext fill:#64748b14,stroke:#64748b,stroke-width:1.5px,stroke-dasharray:4 3
```

## Try it

1. Install the chart with one replica:

   ```sh
   helm install kigumi oci://ghcr.io/kigumi-platform/charts/kigumi --devel \
     -n kigumi --create-namespace
   ```

   This takes the newest release. `--devel` includes pre-releases, which is all there is for now.

2. Add an admin. You choose the password at the prompt:

   ```sh
   kubectl -n kigumi exec -it kigumi-0 -- \
     kigumi plugins exec -c /etc/kigumi/kigumi.yml auth-basic users add admin --groups admins
   ```

3. Open it at <http://localhost:8080>:

   ```sh
   kubectl -n kigumi port-forward service/kigumi 8080:80
   ```

It starts with a sample catalog and keeps its data on one volume.

## Your configuration

`config` is [`kigumi.yml`](configuration.md) as you know it. Put what you change in a file of your own, `values.yaml`:

```yaml
config:
  server:
    baseUrl: https://kigumi.example.com
  plugins:
    - name: auth-oidc
      trustRoot: true
      config:
        issuer: https://login.example.com
        clientID: kigumi
        clientSecretFile: /etc/kigumi/secrets/kigumi/oidc-client-secret
    # … and the other plugins
secrets: [kigumi]
```

- **The chart adds where a plugin runs.** Leave out `run` and `url`. A plugin runs beside core, unless you [give it pods of its own](#plugins-in-pods-of-their-own).
- **A list replaces the default one.** If you set `config.plugins`, name every plugin you want.
- **A change restarts core** one replica at a time.
- **A chart version always installs the same image,** named by its digest. In production, name the version with `--version`.
- **Mistakes stop the install.** Helm checks the values, and core checks `kigumi.yml`. A replica with a wrong file doesn't start, and the others go on.

### Secrets

The chart never holds or makes a secret. You make them, by hand or with a tool such as External Secrets, and name them:

- **`secrets`** lists Secrets for core. Each key is a file, `/etc/kigumi/secrets/<name>/<key>`. Use that path in `config`.
- **`pluginTokens.secretName`** is the Secret with a token for each plugin in its own pods. Its keys are the plugins' names. Core gets all of them, and a plugin only its own.

After you change a Secret, restart what reads it: `kubectl -n kigumi rollout restart statefulset/kigumi`.

### Files

`files` holds small files that aren't secret, such as access policies. Core finds them in `/etc/kigumi/files/`:

```yaml
files:
  team.yaml: |
    # an access policy
```

For anything larger, use a plugin that reads git, or `volumes` and `volumeMounts`.

## Plugins in pods of their own

Turn one on by its name. Its options stay in `config.plugins`:

```yaml
config:
  plugins:
    # …
    - name: docs
      config:
        index: {maxSize: 512MB}
plugins:
  docs:
    enabled: true
    resources:
      limits: {memory: 1536Mi}
```

Make its token before you install or upgrade:

```sh
kubectl -n kigumi create secret generic kigumi-plugin-tokens --from-literal=docs="$(openssl rand -hex 32)"
```

The chart then gives core its address, token and manifest. Give a plugin its own pods when it needs a lot of memory, or when you [don't fully trust it](operations/trusting-plugins.md).

- **It runs from core's image,** so you have one image to pull, and the versions always match. For a [smaller image](containers.md), set `image.repository` and `image.tag`.
- **Your own plugins** work the same way, with your `image`.
- **Plugins of another team** can be in another release or cluster. Leave them out of `plugins`, and give their `url` and `tokenFile` in `config.plugins`.
- **Without a database,** each plugin gets a volume for its records and runs as one replica. If it keeps none, set `persistence.enabled: false`.
- **Sign-in, permission and catalog plugins** can move to their own pods while people use kigumi. Moving one back takes kigumi away for some seconds, because its pods stop first.
- **Some plugins need files that core has too.** Core refuses those apart, unless you set [`sharedFs`](configuration/plugins.md#plugins-that-run-elsewhere).

Each item in `plugins` can have:

| Key | Meaning |
|---|---|
| `enabled` | `true` runs it in its own pods. |
| `replicas`, `resources`, `terminationGracePeriodSeconds` | As for core. `pluginDefaults` has the defaults. |
| `image` | `registry`, `repository`, `tag`, `digest` and `pullPolicy`. The default is core's image, which has every first-party plugin. |
| `command` | Its program. With an `image.repository` of its own, the default is `/usr/local/bin/kigumi-plugin`. |
| `secrets`, `env`, `envFrom`, `volumes`, `volumeMounts` | As for core. |
| `persistence` | `enabled`, `size`, `storageClassName` and `existingClaim`. |
| `serviceAccount` | `name`, `annotations`, and `automountToken` for a plugin that calls the Kubernetes API. |
| `podLabels`, `podAnnotations`, `nodeSelector`, `tolerations`, `affinity` | As in Kubernetes. |

## High availability

Bring a PostgreSQL that survives a failure, such as a managed one or one run by an operator. Then:

```yaml
replicas: 2
secrets: [kigumi]
config:
  server:
    baseUrl: https://kigumi.example.com
    trustedProxies: [10.0.0.0/8]       # your ingress controller's addresses
  database:
    url: postgres://db.example.com:5432/kigumi
    keyFile: /etc/kigumi/secrets/kigumi/database-key
    adminUrlFile: /etc/kigumi/secrets/kigumi/database-admin-url
  audit:
    signingKeyFile: /etc/kigumi/secrets/kigumi/audit-key
```

Every replica gets the same keys from the Secret. Make it once, and keep a copy in your secret store:

```sh
kubectl -n kigumi create secret generic kigumi \
  --from-literal=database-key="$(openssl rand -hex 32)" \
  --from-file=database-admin-url=./database-admin-url \
  --from-file=audit-key=<(openssl genpkey -algorithm ed25519)
```

The chart does the rest of what [High availability](operations/high-availability.md) asks for on Kubernetes. It spreads replicas over nodes and zones, keeps one running while nodes are drained, and gives core time to stop.

There is no autoscaling for core. Each replica holds the whole catalog, so more of them don't hold more.

## Open it to people

Set `config.server.baseUrl`, and turn on one of these. Both take the host from it:

```yaml
ingress:
  enabled: true
  className: nginx
  annotations: {cert-manager.io/cluster-issuer: letsencrypt}
  tlsSecretName: kigumi-tls
```

```yaml
httpRoute:
  enabled: true
  parentRefs: [{name: public, namespace: gateways}]
```

Pages keep an event stream open. Set the idle timeout of your load balancer to 60 seconds or more.

## Who can connect

Network policies are on by default. They only work if your cluster's network plugin enforces them.

| To | From |
|---|---|
| A plugin in its own pods | Core |
| Core | Everyone, who then has to sign in. With `networkPolicy.coreFrom`, only those and the plugins. |
| Core's metrics | `networkPolicy.metricsFrom`. If that is empty and the ServiceMonitor is on, every namespace. |

The chart doesn't limit what core and plugins connect to, because that depends on your setup.

Every pod runs as a user that isn't root, with a read-only disk, no Linux capabilities and no Kubernetes API token. This fits the `restricted` Pod Security Standard.

## Monitoring

With the Prometheus Operator:

```yaml
monitoring:
  serviceMonitor: {enabled: true, labels: {release: prometheus}}
  prometheusRule: {enabled: true, labels: {release: prometheus}}
  dashboard: {enabled: true}
```

The labels are the ones your Prometheus and Grafana look for. You get kigumi's [alerts](operations/alerts.md) and its Grafana dashboard.

## Upgrade

1. Read the release notes and back up the database.
2. Run `helm upgrade` with your values and the version you want. Chart versions have no `v`:

   ```sh
   helm upgrade kigumi oci://ghcr.io/kigumi-platform/charts/kigumi --version 1.2.3 \
     -n kigumi -f values.yaml
   ```

3. Wait for `kubectl -n kigumi rollout status statefulset/kigumi`.

Core and plugins restart at the same time, each one replica at a time. That is safe: [old and new versions work side by side](operations/high-availability.md#upgrade). With one replica, kigumi is away for a moment.

**To go back,** run `helm rollback kigumi -n kigumi`. A wrong `kigumi.yml` needs no more than that, or an upgrade with the right one.

**If a rollout doesn't go on,** look for a replica of core that runs but isn't ready, and delete its pod. Kubernetes doesn't always replace such a pod by itself.

`helm test kigumi -n kigumi` checks that kigumi answers and is healthy.

## With GitOps

The chart gives the same output each time and reads nothing from the cluster, so Argo CD and Flux work without special settings. For Argo CD:

```yaml
apiVersion: argoproj.io/v1alpha1
kind: Application
metadata: {name: kigumi, namespace: argocd}
spec:
  project: default
  destination: {server: https://kubernetes.default.svc, namespace: kigumi}
  source:
    repoURL: ghcr.io/kigumi-platform/charts
    chart: kigumi
    targetRevision: 1.2.3
    helm:
      valuesObject:
        replicas: 2
        # … your values
```

Keep Secrets out of git. Name the ones that External Secrets or a similar tool makes.

## Remove it

`helm uninstall kigumi -n kigumi` keeps the volumes, because they hold the audit log and records. Delete the PersistentVolumeClaims yourself when you no longer need them.

## All values

<!-- values: made from values.yaml -->

| Value | Meaning |
|---|---|
| `nameOverride` | Used in place of the chart's name in resource names. |
| `fullnameOverride` | The whole name of core's resources, in place of `<release>-kigumi`. |
| `image.registry` | The registry and path all images are in, such as `ghcr.io/acme`. An image's own `registry` wins. Default: `ghcr.io/kigumi-platform`. |
| `image.repository` | Core's image. It must hold the plugins that run beside core, as the bundle does. Default: `kigumi-bundle`. |
| `image.tag` | The tag. Empty is the chart's appVersion. |
| `image.digest` | The digest, such as `sha256:…`. It wins over the tag. |
| `image.pullPolicy` | When nodes pull images. Default: `IfNotPresent`. |
| `imagePullSecrets` | Names of Secrets for a private registry, as `[{name: registry}]`. |
| `replicas` | Replicas of core. More than one needs `config.database`. Default: `1`. |
| `config` | `kigumi.yml`, with [every option](configuration.md) it has. The chart adds where each plugin runs. Never put a secret here: name a file in a Secret from `secrets`. The default is in `values.yaml`. |
| `secrets` | Names of Secrets to mount in core. The keys of each are files in `/etc/kigumi/secrets/<name>/`. |
| `files` | Files for core that aren't secret, by name, in `/etc/kigumi/files/`. |
| `env` | Environment variables for core, as in a container's `env`. |
| `envFrom` | ConfigMaps and Secrets core takes environment variables from, as in a container's `envFrom`. |
| `volumes` | More volumes for core's pods. |
| `volumeMounts` | Where to mount them in core. |
| `plugins` | Plugins that run in pods of their own, by name. Options for the plugin itself go in `config.plugins`. |
| `pluginTokens.secretName` | The Secret with the token core and each plugin in its own pods share. Its keys are the plugins' names. Default: `kigumi-plugin-tokens`. |
| `pluginDefaults` | What each plugin in its own pods has, unless its item in `plugins` says otherwise. The default is in `values.yaml`. |
| `persistence.enabled` | Keep each replica's data, such as its audit log, on a volume of its own. Default: `true`. |
| `persistence.size` | The volume's size. Default: `10Gi`. |
| `persistence.storageClassName` | The StorageClass. Empty is the cluster's default. |
| `persistence.accessModes` | How the volume is mounted. Default: `[ReadWriteOnce]`. |
| `persistence.whenDeleted` | What happens to the volumes when the release is removed: Retain or Delete. Default: `Retain`. |
| `persistence.whenScaled` | What happens to the volume of a replica that is scaled away: Retain or Delete. Default: `Retain`. |
| `resources` | CPU and memory of core and the plugins beside it. The default is in `values.yaml`. |
| `service.type` | The type of the Service people and tools reach core through. Default: `ClusterIP`. |
| `service.port` | Its port. Default: `80`. |
| `service.annotations` | Its annotations. |
| `ingress.enabled` | Make an Ingress. It needs `config.server.baseUrl`, whose host it uses. Default: `false`. |
| `ingress.className` | The IngressClass. |
| `ingress.annotations` | Annotations, such as for cert-manager. |
| `ingress.tlsSecretName` | The Secret with the TLS certificate. Empty leaves TLS to the controller. |
| `httpRoute.enabled` | Make a Gateway API HTTPRoute. It needs `config.server.baseUrl`, whose host it uses. Default: `false`. |
| `httpRoute.parentRefs` | The Gateways it belongs to. |
| `httpRoute.annotations` | Its annotations. |
| `networkPolicy.enabled` | Allow only core to reach plugins, and only `coreFrom`, plugins and `metricsFrom` to reach core. Default: `true`. |
| `networkPolicy.coreFrom` | Who may open kigumi, as NetworkPolicy peers. Empty is everyone, who then still has to sign in. |
| `networkPolicy.metricsFrom` | Who may read metrics, as NetworkPolicy peers. Empty is nobody, unless `monitoring.serviceMonitor` is on: then every namespace. |
| `monitoring.serviceMonitor.enabled` | Make a ServiceMonitor for the Prometheus Operator. It scrapes each replica of core. Default: `false`. |
| `monitoring.serviceMonitor.interval` | How often. Default: `30s`. |
| `monitoring.serviceMonitor.labels` | Labels your Prometheus looks for. |
| `monitoring.prometheusRule.enabled` | Make a PrometheusRule with kigumi's alerts. Default: `false`. |
| `monitoring.prometheusRule.labels` | Labels your Prometheus looks for. |
| `monitoring.dashboard.enabled` | Make a ConfigMap with kigumi's Grafana dashboard. Default: `false`. |
| `monitoring.dashboard.labels` | Labels your Grafana looks for. The default is in `values.yaml`. |
| `podDisruptionBudget.enabled` | Drain one replica at a time. Made only for core and plugins with more than one replica. Default: `true`. |
| `serviceAccount.create` | Make a ServiceAccount for core and one for each plugin in its own pods. Default: `true`. |
| `serviceAccount.name` | Core's ServiceAccount. Empty is the chart's name for it. |
| `serviceAccount.annotations` | Annotations for core's, such as for a cloud identity. |
| `commonLabels` | Labels for every resource. |
| `podAnnotations` | Annotations for core's pods. |
| `podLabels` | Labels for core's pods. |
| `podSecurityContext` | The security settings of every pod. The default is in `values.yaml`. |
| `securityContext` | The security settings of every container. The default is in `values.yaml`. |
| `terminationGracePeriodSeconds` | How long core has to finish requests and stop its plugins. Default: `90`. |
| `priorityClassName` | The PriorityClass of every pod. |
| `nodeSelector` | Which nodes core's pods may run on. |
| `tolerations` | Tolerations of core's pods. |
| `affinity` | Affinity of core's pods. |
| `topologySpreadConstraints` | How core's replicas spread. Empty spreads them over nodes and zones where possible. |

<!-- /values -->
