# kigumi on Kubernetes

Values for kigumi's [Helm chart](../../../kigumi/docs/kubernetes.md), to try high availability on a test cluster:

- **Two replicas of core,** with the sign-in, permission, catalog and UI plugins beside it.
- **`notifications`** with two replicas, and **`api-docs`** with one, in pods of their own.
- **One PostgreSQL** that takes only encrypted connections. In production, use one with a standby.

Your cluster needs a default StorageClass, and a network plugin that enforces network policies.

## Run it

1. Build the image, and push it to a registry your cluster can pull from:

   ```sh
   make image-push BUNDLE=1 REGISTRY=registry.example.com/kigumi
   ```

2. In this folder, make the keys, the tokens and a certificate for PostgreSQL:

   ```sh
   kubectl create namespace kigumi
   ./make-secrets.sh | kubectl -n kigumi create -f -
   ```

   Do this once. With another database key, kigumi can't use its database any more.

3. Start PostgreSQL and kigumi. The chart is in the kigumi core repository:

   ```sh
   kubectl -n kigumi apply -f postgres.yaml
   helm install kigumi ../../../kigumi/charts/kigumi -n kigumi -f values.yaml \
     --set image.registry=registry.example.com/kigumi --set image.tag=<tag> --wait
   ```

4. Add an admin. You choose the password at the prompt:

   ```sh
   kubectl -n kigumi exec -it kigumi-0 -- \
     kigumi plugins exec -c /etc/kigumi/kigumi.yml auth-basic users add admin --groups admins
   ```

5. Open <http://localhost:18080> and sign in as `admin`:

   ```sh
   kubectl -n kigumi port-forward service/kigumi 18080:80
   ```

`make helm-smoke` does all of this on a running minikube, in a namespace of its own, and removes it again.

## Break it

Kill a replica while you use it. `port-forward` stays with one pod, so use an Ingress or a NodePort to see the other one take over:

```sh
kubectl -n kigumi delete pod kigumi-0 --grace-period=0 --force
```

A `kigumi.yml` with a mistake stops at the first replica, and the other goes on:

```sh
helm upgrade kigumi ../../../kigumi/charts/kigumi -n kigumi --reuse-values --set config.server.nonsense=1
helm rollback kigumi -n kigumi
```
