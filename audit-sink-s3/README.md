# audit-sink-s3

Keeps a copy of core's [audit log](../../kigumi/docs/operations.md#audit-sinks) in S3 or S3-compatible object storage, such as MinIO, Ceph or Cloudflare R2. With the bucket's Object Lock, each object is locked for as long as you must keep it: nobody can delete or change it before then, in compliance mode not even the account's root. That gives auditors a copy whoever runs kigumi cannot rewrite.

It provides `audit-sink.v1`. Core sends it events only when `audit.sinks` names it.

## Quick start

Make the bucket with Object Lock on. It can only be turned on when the bucket is made:

```sh
aws s3api create-bucket --bucket acme-kigumi-audit --object-lock-enabled-for-bucket \
  --create-bucket-configuration LocationConstraint=eu-central-1
```

```yaml
plugins:
  - name: audit-sink-s3
    run: ./kigumi-plugins/audit-sink-s3/bin/audit-sink-s3
    config:
      endpoint: https://s3.eu-central-1.amazonaws.com
      region: eu-central-1
      bucket: acme-kigumi-audit
      objectLock: { mode: compliance, retainDays: 2555 }   # seven years
      encryption: kms
audit:
  sinks:
    - plugin: audit-sink-s3
      batchWait: 1m        # fewer, bigger objects
      maxDelay: 30m
```

Give the plugin a role or keys that may only put and read objects (`s3:PutObject`, `s3:PutObjectRetention`, `s3:GetObject`, `s3:ListBucket`, `s3:GetBucketObjectLockConfiguration`), never delete them.

## What it keeps

- **One object per batch:** `<prefix><instance>/<yyyy>/<mm>/<dd>/<first>-<last>.jsonl`, such as `kigumi-audit/kigumi-0/2026/12/14/00000000000000000001-00000000000000000042.jsonl`. It holds the events as core wrote them, one per line, unchanged, so their hashes still match. With `schema: ocsf`, objects end in `.ocsf.jsonl` and hold [OCSF](../../kigumi/docs/audit-events.md#ocsf-output) events, each with the event as core wrote it under `unmapped.kigumi`; `kigumi audit verify` checks them from that. For Amazon Security Lake, see [Sending to a SIEM](../../kigumi/docs/operations.md#sending-to-a-siem). The day is that of the batch's first event, UTC. The seqs are zero-padded, so names sort in order.
- **Metadata:** `kigumi-instance`, `kigumi-first` and `kigumi-last`.
- **The checkpoint keys:** the public key of each checkpoint, at `<prefix><instance>/keys/<keyId>.pem`, put once. With the keys beside the events, the copy can be checked without core.
- **Retention:** with `objectLock`, each object, keys included, is locked for `retainDays` from when it is put.
- **Encryption:** `s3` (SSE-S3) or `kms` (SSE-KMS); `none` leaves it to the bucket's default encryption.

## Delivery

- The plugin answers core only once the store took the object. Anything else, and core sends the same events again later, until the store takes them: nothing is skipped.
- A batch sent again after a failure may start or end elsewhere than before, so two objects can hold the same events. The same instance and seq is the same event: deduplicate on it when you read the objects.
- Set `batchWait` on the sink in `audit.sinks`: a quiet system otherwise puts an object per event or so. Each object costs a request, and with Object Lock it cannot be cleaned up early.
- Keys are read from `accessKeyFile` and `secretKeyFile` at each request, so new ones take effect without a restart. Without them, the plugin uses the AWS environment (`AWS_ACCESS_KEY_ID`, or `AWS_WEB_IDENTITY_TOKEN_FILE` as on EKS) or the instance's role.
- The health condition `SinkReachable` says whether the last batch was put, and whether the bucket is there with Object Lock on when `objectLock` asks for it; see it with `kigumi status`.

## Configuration

| Key | Default | Description |
|---|---|---|
| `endpoint` | `https://s3.amazonaws.com` | The object storage's URL: `https`, or `http` to a loopback address only. Such as `https://s3.eu-central-1.amazonaws.com`, or a MinIO, Ceph or R2 endpoint |
| `region` | | The bucket's region, such as `eu-central-1`; default asked of the storage |
| `bucket` | | The bucket events go in. With `objectLock` it must have Object Lock on |
| `prefix` | `kigumi-audit/` | Put before every object's name |
| `pathStyle` | `false` | Address the bucket in the path (`https://host/bucket/...`), as many S3-compatible stores need, rather than in the host name |
| `accessKeyFile` | | A file holding the access key id, with `secretKeyFile`, read for each request. Unset, the AWS environment or the instance's role |
| `secretKeyFile` | | A file holding the secret access key, such as a mounted secret; with `accessKeyFile` |
| `objectLock` | | Lock each object: `mode` and `retainDays`. The bucket must have Object Lock on; the plugin checks it |
| `objectLock.mode` | | `compliance`: no one can lift the lock; `governance`: those with `s3:BypassGovernanceRetention` can |
| `objectLock.retainDays` | | How many days each object is locked, 1 to 36500, such as `2555` for seven years |
| `legalHold` | `false` | Put each new object under an S3 legal hold, which keeps it whatever its retention until someone with `s3:PutObjectLegalHold` lifts it. A storage control for every object, apart from core's legal holds (`kigumi audit hold`), which hold the events of one matter and which this sink does not apply to objects: Object Lock's retention (`objectLock`) keeps them as long as it says. Objects written before keep what they had. The bucket must have Object Lock on; the plugin checks it |
| `encryption` | `none` | Server-side encryption: `none` (the bucket's default), `s3` (SSE-S3) or `kms` (SSE-KMS) |
| `kmsKeyId` | | The KMS key for `encryption: kms`; default the account's S3 key |
| `caFile` | | A PEM file of the certificate authorities to trust for the endpoint; default the system's |
| `schema` | `kigumi` | `kigumi`: events as core wrote them, whose hashes and checkpoints `kigumi audit verify` checks; `ocsf`: [OCSF](../../kigumi/docs/audit-events.md#ocsf-output) 1.1.0 events, for SIEMs and data lakes that take OCSF, each with the event as core wrote it under `unmapped.kigumi` |

## Development

```sh
make build
make test
```

`TestRealStore` runs against a real store when its settings are in the environment: `AUDIT_SINK_S3_ENDPOINT`, `AUDIT_SINK_S3_REGION`, `AUDIT_SINK_S3_BUCKET`, `AUDIT_SINK_S3_ACCESS_KEY` and `AUDIT_SINK_S3_SECRET_KEY`. It makes the bucket with Object Lock on when it is not there, puts a batch locked in governance mode for a day under `kigumi-test/`, then checks that the store holds the lock and refuses to delete it.

Without a cloud account, run it against [Versity S3 Gateway](https://github.com/versity/versitygw) (Apache-2.0), which serves S3 with Object Lock from a directory:

```sh
docker run -d --name s3test -p 127.0.0.1:7070:7070 \
  -e ROOT_ACCESS_KEY=testroot -e ROOT_SECRET_KEY=testroot-secret \
  --entrypoint sh docker.io/versity/versitygw:v1.12.0 \
  -c 'mkdir -p /tmp/data /tmp/vers && exec versitygw posix --versioning-dir /tmp/vers /tmp/data'

AUDIT_SINK_S3_ENDPOINT=http://127.0.0.1:7070 AUDIT_SINK_S3_REGION=us-east-1 \
AUDIT_SINK_S3_BUCKET=kigumi-audit-test AUDIT_SINK_S3_ACCESS_KEY=testroot \
AUDIT_SINK_S3_SECRET_KEY=testroot-secret go test -run TestRealStore -v .

docker rm -f s3test
```

Podman works the same, `podman` in place of `docker`. Before relying on a store in production, run it once against that store, such as a throwaway AWS S3 or R2 bucket.
