# Set up Argo CD

The plugin needs a token that can read applications, and nothing else. You need admin access to Argo CD to make one.

This works with Argo CD 2.14 and later.

## 1. Add an account

An account for the plugin has a token but no password, so nobody can sign in with it.

With Argo CD's Helm chart:

```yaml
configs:
  cm:
    accounts.kigumi: apiKey
  rbac:
    policy.csv: |
      p, role:kigumi, applications, get, */*, allow
      g, kigumi, role:kigumi
```

Without the chart, add the same keys to the ConfigMaps `argocd-cm` and `argocd-rbac-cm`.

To let kigumi read only some projects, name them:

```csv
p, role:kigumi, applications, get, payments/*, allow
p, role:kigumi, applications, get, shared/*, allow
g, kigumi, role:kigumi
```

**Applications in any namespace:** if you use them, a policy's object has the namespace too, such as `payments/payments-apps/*`.

## 2. Make the token

```sh
argocd login argocd.example.com
argocd account generate-token --account kigumi > prod
```

Give the file to kigumi, for example as a Kubernetes Secret that you mount at the plugin's `secretsDir`:

```sh
kubectl create secret generic kigumi-argocd --from-file=prod
```

To replace the token later, change the file. The plugin reads it on every call, so you don't restart anything. An open stream moves to the new token within 30 minutes. Then delete the old token in Argo CD.

## 3. Check the token

```sh
curl -H "Authorization: Bearer $(cat prod)" \
  "https://argocd.example.com/api/v1/applications?fields=items.metadata.name"
```

- **A list of names:** it works.
- **`401`:** the token is wrong, or its account is gone.
- **An empty list:** the account has no permission. Argo CD doesn't say so, it only leaves out what the token can't read. Check the policy.

## 4. Let kigumi read and show

The plugin reads the entities whose deployments it shows, and people need the permission to see deployments:

```yaml
apiVersion: rbac.kigumi/v1
kind: Role
metadata: {name: deployment-source}
spec:
  permissions: [catalog.entity.read]
---
apiVersion: rbac.kigumi/v1
kind: RoleBinding
metadata: {name: deployment-source-argocd}
spec:
  role: deployment-source
  plugins: [deployment-source-argocd]
---
# People see the deployments of what their groups own.
apiVersion: rbac.kigumi/v1
kind: Policy
metadata: {name: deployment-history}
spec:
  rules:
    - effect: allow
      subjects: ["*"]
      permissions: [deployment-source.history.read]
      resources: {types: [catalog-entity]}
      when: ownerDepth >= 0
```

## Argo CD with its own certificate

A new Argo CD makes a certificate that no computer trusts. Save it, and set `caFile` to the file:

```sh
kubectl -n argocd get secret argocd-secret -o jsonpath='{.data.tls\.crt}' | base64 -d > argocd.pem
```

```yaml
servers:
  - id: prod
    url: https://argocd-server.argocd.svc
    publicUrl: https://argocd.example.com
    caFile: /etc/kigumi/argocd.pem
```

The address in `url` must be one the certificate names. The plugin has no option to skip the check, as it would send the token to anyone who answers.

If you turned off TLS in Argo CD (`server.insecure`), `http` works. Then anyone on the network between can read the token.

## Argo CD behind a proxy

The plugin keeps a stream open, on `/api/v1/stream/applications`. A proxy that collects a response before it sends it on stops the changes. With ingress-nginx, turn that off:

```yaml
metadata:
  annotations:
    nginx.ingress.kubernetes.io/proxy-buffering: "off"
```

A proxy can also close a stream that is quiet for a while. The plugin opens it again, so nothing is lost.

If kigumi runs in the same cluster, skip the proxy: set `url` to the Service, and `publicUrl` to the address people use.

## Test against a real Argo CD

If you change the plugin, run its test against your own Argo CD. It only reads:

```sh
export KIGUMI_TEST_ARGOCD_URL=https://argocd.example.com
export KIGUMI_TEST_ARGOCD_TOKEN_FILE=$PWD/prod
export KIGUMI_TEST_ARGOCD_CA_FILE=$PWD/argocd.pem   # if it has its own certificate
go test -run TestRealArgoCD -v .
```

It prints what each application would show.
