# kigumi on Kubernetes

The Helm chart in [`charts/kigumi`](https://kigumi.sadman.xyz/kigumi) runs kigumi on Kubernetes, from one replica to [high availability](operations/high-availability.md). You need Kubernetes 1.29 or later, Helm 3.14 or later, and a StorageClass whose volumes a user that isn't root can write to.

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

1. [Build the images](containers.md#building) and push them to a registry your cluster can pull from.
2. Install the chart with one replica:

   ```sh
   helm install kigumi charts/kigumi -n kigumi --create-namespace \
     --set image.registry=registry.example.com/kigumi --set image.tag=<tag>
   ```

3. Add an admin. You choose the password at the prompt:

   ```sh
   kubectl -n kigumi exec -it kigumi-0 -- \
     kigumi plugins exec -c /etc/kigumi/kigumi.yml auth-basic users add admin --groups admins
   ```

4. Open it at <http://localhost:8080>:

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
2. Run `helm upgrade` with your values.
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
    repoURL: https://git.example.com/platform/kigumi.git
    path: charts/kigumi
    targetRevision: <version>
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

| Value | Default | Meaning |
|---|---|---|
| `nameOverride` | none | Used in place of the chart's name in resource names. |
| `fullnameOverride` | none | The whole name of core's resources, in place of <release>-kigumi. |
| `image.registry` | `localhost` | The registry and path all images are in, such as ghcr.io/acme. An image's own `registry` wins. |
| `image.repository` | `kigumi-bundle` | Core's image. It must hold the plugins that run beside core, as the bundle does. |
| `image.tag` | none | The tag. Empty is the chart's appVersion. |
| `image.digest` | none | The digest, such as sha256:…. It wins over the tag. |
| `image.pullPolicy` | `IfNotPresent` | When nodes pull images. |
| `imagePullSecrets` | none | Names of Secrets for a private registry, as `[{name: registry}]`. |
| `replicas` | `1` | Replicas of core. More than one needs `config.database`. |
| `config` | see values.yaml | kigumi.yml, as docs/configuration.md describes it. The chart adds where each plugin runs. Never put a secret here: name a file in a Secret from `secrets`. |
| `secrets` | none | Names of Secrets to mount in core. The keys of each are files in /etc/kigumi/secrets/<name>/. |
| `files` | none | Files for core that aren't secret, by name, in /etc/kigumi/files/. |
| `env` | none | Environment variables for core, as in a container's `env`. |
| `envFrom` | none | ConfigMaps and Secrets core takes environment variables from, as in a container's `envFrom`. |
| `volumes` | none | More volumes for core's pods. |
| `volumeMounts` | none | Where to mount them in core. |
| `plugins` | none | Plugins that run in pods of their own, by name. Options for the plugin itself go in `config.plugins`. |
| `pluginTokens.secretName` | `kigumi-plugin-tokens` | The Secret with the token core and each plugin in its own pods share. Its keys are the plugins' names. |
| `pluginDefaults` | see values.yaml | What each plugin in its own pods has, unless its item in `plugins` says otherwise. |
| `persistence.enabled` | `true` | Keep each replica's data, such as its audit log, on a volume of its own. |
| `persistence.size` | `10Gi` | The volume's size. |
| `persistence.storageClassName` | none | The StorageClass. Empty is the cluster's default. |
| `persistence.accessModes` | `[ReadWriteOnce]` | How the volume is mounted. |
| `persistence.whenDeleted` | `Retain` | What happens to the volumes when the release is removed: Retain or Delete. |
| `persistence.whenScaled` | `Retain` | What happens to the volume of a replica that is scaled away: Retain or Delete. |
| `resources` | see values.yaml | CPU and memory of core and the plugins beside it. |
| `service.type` | `ClusterIP` | The type of the Service people and tools reach core through. |
| `service.port` | `80` | Its port. |
| `service.annotations` | none | Its annotations. |
| `ingress.enabled` | `false` | Make an Ingress. It needs `config.server.baseUrl`, whose host it uses. |
| `ingress.className` | none | The IngressClass. |
| `ingress.annotations` | none | Annotations, such as for cert-manager. |
| `ingress.tlsSecretName` | none | The Secret with the TLS certificate. Empty leaves TLS to the controller. |
| `httpRoute.enabled` | `false` | Make a Gateway API HTTPRoute. It needs `config.server.baseUrl`, whose host it uses. |
| `httpRoute.parentRefs` | none | The Gateways it belongs to. |
| `httpRoute.annotations` | none | Its annotations. |
| `networkPolicy.enabled` | `true` | Allow only core to reach plugins, and only `coreFrom`, plugins and `metricsFrom` to reach core. |
| `networkPolicy.coreFrom` | none | Who may open kigumi, as NetworkPolicy peers. Empty is everyone, who then still has to sign in. |
| `networkPolicy.metricsFrom` | none | Who may read metrics, as NetworkPolicy peers. Empty is nobody, unless `monitoring.serviceMonitor` is on: then every namespace. |
| `monitoring.serviceMonitor.enabled` | `false` | Make a ServiceMonitor for the Prometheus Operator. It scrapes each replica of core. |
| `monitoring.serviceMonitor.interval` | `30s` | How often. |
| `monitoring.serviceMonitor.labels` | none | Labels your Prometheus looks for. |
| `monitoring.prometheusRule.enabled` | `false` | Make a PrometheusRule with kigumi's alerts. |
| `monitoring.prometheusRule.labels` | none | Labels your Prometheus looks for. |
| `monitoring.dashboard.enabled` | `false` | Make a ConfigMap with kigumi's Grafana dashboard. |
| `monitoring.dashboard.labels` | see values.yaml | Labels your Grafana looks for. |
| `podDisruptionBudget.enabled` | `true` | Drain one replica at a time. Made only for core and plugins with more than one replica. |
| `serviceAccount.create` | `true` | Make a ServiceAccount for core and one for each plugin in its own pods. |
| `serviceAccount.name` | none | Core's ServiceAccount. Empty is the chart's name for it. |
| `serviceAccount.annotations` | none | Annotations for core's, such as for a cloud identity. |
| `commonLabels` | none | Labels for every resource. |
| `podAnnotations` | none | Annotations for core's pods. |
| `podLabels` | none | Labels for core's pods. |
| `podSecurityContext` | see values.yaml | The security settings of every pod. |
| `securityContext` | see values.yaml | The security settings of every container. |
| `terminationGracePeriodSeconds` | `90` | How long core has to finish requests and stop its plugins. |
| `priorityClassName` | none | The PriorityClass of every pod. |
| `nodeSelector` | none | Which nodes core's pods may run on. |
| `tolerations` | none | Tolerations of core's pods. |
| `affinity` | none | Affinity of core's pods. |
| `topologySpreadConstraints` | none | How core's replicas spread. Empty spreads them over nodes and zones where possible. |

<!-- /values -->
