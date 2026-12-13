# kigumi with Compose

kigumi on one host, from container images:

- **`kigumi`:** the bundle image. Core runs the trust root (auth-basic,
  permission-rbac, catalog) and the UI as plugins it manages, inside its own
  container.
- **`api-docs`:** a plugin in a container of its own, as an external plugin.
  Run any plugin you do not trust as much as core this way.

Both are hardened: non-root, read-only root filesystem, no capabilities, no
privilege escalation. Data lives in the `kigumi-data` volume.

## Run it

1. Build the images, in this repository (kigumi core must be checked out next
   to it):

   ```sh
   make bundle
   make image PLUGIN=api-docs
   ```

   Or use published images: set `KIGUMI_BUNDLE_IMAGE` and
   `KIGUMI_API_DOCS_IMAGE` to them, pinned by digest.

2. Make the token core and api-docs share:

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

5. Open <http://127.0.0.1:8080> and sign in as `admin`. To use another
   port, set `KIGUMI_PORT` before `up`.

`docker compose ps` shows both containers healthy once every plugin is
ready.

## Make it yours

- **Your catalog:** mount your catalog folder read-only and point
  `catalog-source-fs`'s `path` at it in `kigumi.yml`.
- **Your policies:** the example policies make group `admins` all-powerful and
  let everyone else read what their groups own. Mount your own policy folder
  and list it under `permission-rbac`'s `sources`.
- **More plugins:** every plugin is in the bundle, under
  `/usr/lib/kigumi/plugins/<name>/<name>`. Add one to `kigumi.yml` with that
  `run` path, or run its own image as `api-docs` is run here, with a token of
  its own in `make-secrets.sh`.
- **Expose it:** put a TLS reverse proxy in front and set `server.baseUrl` to
  the URL people open.

Every option is in kigumi's `docs/configuration.md` and each plugin's README.
Running the images elsewhere, such as on Kubernetes, is in kigumi's
`docs/containers.md`.
