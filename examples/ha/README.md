# kigumi with replicas

A complete [high availability](../../../kigumi/docs/operations/high-availability.md) setup on one machine, to try what happens when a part of it dies:

- **`loadbalancer`:** HAProxy, in front of core.
- **`kigumi-0` and `kigumi-1`:** two replicas of core, each with its own sign-in, permission, catalog and UI plugins.
- **`notifications` and `notify-webhook`:** two replicas each, in containers of their own.
- **`postgres`:** what the replicas share. It takes only encrypted connections.

It isn't highly available itself: everything is on one machine, and there is one PostgreSQL. For production, spread the replicas and use a PostgreSQL with a standby.

## Run it

1. In this folder, make the keys, tokens and certificate:

   ```sh
   ./make-secrets.sh
   ```

2. Start it:

   ```sh
   docker compose up -d      # or: podman compose up -d
   ```

3. Add an admin. You choose the password at the prompt:

   ```sh
   docker compose exec kigumi-0 kigumi plugins exec -c /etc/kigumi/kigumi.yml auth-basic \
     users add admin --groups admins
   ```

4. Open <http://127.0.0.1:8080> and sign in as `admin`. For another port, set `KIGUMI_PORT` before `up`.

**Home → Status** lists the replicas of core, and how many of each plugin are ready.

It runs the newest release. For another image, set `KIGUMI_BUNDLE_IMAGE`, such as to `localhost/kigumi-bundle:local` after `make bundle`.

## Break it

Keep the Status page open, and try:

```sh
docker compose kill -s KILL kigumi-0     # you stay signed in, at kigumi-1
docker compose start kigumi-0

docker compose stop kigumi-1             # as in an upgrade: no request fails
docker compose start kigumi-1

docker compose restart postgres          # pages answer 503 for a moment, then go on
```

`make failover` does this and more by itself, with a copy of this setup. It takes about 5 minutes. While someone is signed in and the catalog keeps changing, it stops and kills replicas, restarts PostgreSQL and drops its connections. It fails when:

- someone is signed out
- requests fail for longer than the load balancer needs to notice
- a change doesn't reach everyone, or reaches them twice
- a changed component isn't measured on a scorecard

## Make it yours

Use `kigumi.yml`, `compose.yaml` and `haproxy.cfg` as a start. [High availability](../../../kigumi/docs/operations/high-availability.md) has what each part needs, and how to upgrade, back up and switch to another region.
