# kigumi with Compose

kigumi on one host, from container images:

- **`kigumi`:** the bundle image. Core runs the sign-in, permission, catalog and UI plugins inside its own container.
- **`api-docs`:** a plugin in its own container. Run any plugin this way that you don't trust as much as core.

Both run as a non-root user with a read-only file system, no capabilities and no way to gain privileges. Data is in the `kigumi-data` volume.

## Run it

1. Build the images in this repository. The kigumi core repository must be next to it:

   ```sh
   make bundle
   make image PLUGIN=api-docs
   ```

   To use published images instead, set `KIGUMI_BUNDLE_IMAGE` and `KIGUMI_API_DOCS_IMAGE`. Pin them by digest.

2. In this folder, make the token that core and api-docs share:

   ```sh
   ./make-secrets.sh
   ```

3. Start it:

   ```sh
   docker compose up -d      # or: podman compose up -d
   ```

4. Add an admin. You choose the password at the prompt:

   ```sh
   docker compose exec kigumi /usr/lib/kigumi/plugins/auth-basic/auth-basic \
     users add admin --groups admins --data-dir /data/auth-basic
   ```

5. Open <http://127.0.0.1:8080> and sign in as `admin`. For another port, set `KIGUMI_PORT` before `up`.

`docker compose ps` shows both containers as healthy once people can sign in. `kigumi status` tells when every plugin is ready.

## Make it yours

- **Your catalog:** mount your catalog folder read-only. Point `catalog-source-fs`'s `path` at it in `kigumi.yml`.
- **Your policies:** mount your policy folder and list it in `permission-rbac`'s `sources`. The example policies let the group `admins` do everything, and everyone else read what their groups own.
- **More plugins:** every plugin is in the bundle. Add one to `kigumi.yml` with `run: /usr/lib/kigumi/plugins/<name>/<name>`. Or run its own image, as `api-docs` does here, with its own token in `make-secrets.sh`.
- **Other people:** put a TLS reverse proxy in front, and set `server.baseUrl` to the URL people open.

Next: [kigumi's configuration](../../../kigumi/docs/configuration.md), and [containers](../../../kigumi/docs/containers.md) for Kubernetes and other platforms.
