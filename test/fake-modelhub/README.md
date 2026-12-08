# fake-modelhub

A test-only stand-in for Hugging Face and ModelScope that a real-host test
run points the platform at. It serves the model repositories under a
directory, for both sites. It is not part of any release
package.

```sh
CGO_ENABLED=0 go build -o fake-modelhub ./test/fake-modelhub
./fake-modelhub seed  --root /srv/fake-hub
./fake-modelhub serve --root /srv/fake-hub --listen 0.0.0.0:8890
```

`seed` writes `gpuworks-fixture/tiny-qwen3`: a Qwen3-shaped model of about
4 MiB in two safetensors shards with an index, a byte-level BPE
`tokenizer.json`, a chat template and a README. The tensors have the shapes
`config.json` declares and random BF16 values, so registration reads a real
architecture and size and `test/fake-engine` starts on it; it is not a model
to infer with. Seeding a root that already holds it changes nothing.

Any other repository is served too: lay it out as `<root>/<org>/<name>/`
(a snapshot of a real model works, also as a link to one, including a hub client's cache snapshot
whose files are links into its blob store). Each repository has one commit, derived
from its files' contents; `serve` prints it at start, followed by
`serving http://<address>`.

## Pointing the platform at it

Add a site rule per hub (`POST /api/v1/pull/source-rules`), with the hub as
the only endpoint and `control_plane` on so the management node reads metadata
through it too:

```json
{"match": "https://huggingface.co", "endpoints": ["http://<host>:8890"], "allow_upstream": false, "control_plane": true}
{"match": "https://modelscope.cn",   "endpoints": ["http://<host>:8890"], "allow_upstream": false, "control_plane": true}
```

The management node reaches a loopback address only when `server.yaml` lists
it in `outbound_allow_private_hosts`, and a private address too while
`outbound_restrict_private_hosts` is on: list the hub's host there when it runs
on the server's own machine or the server restricts private addresses.

## What it answers

Hugging Face: `/api/models/<repo>` (record, `?blobs=true`),
`/api/models/<repo>/revision/<rev>`, `/api/models/<repo>/tree/<rev>[/<dir>]`
(`?recursive=true`), `/api/{organizations,users}/<name>/avatar`, and
`/<repo>/resolve/<rev>/<path>`, where an LFS file (safetensors and the other
patterns of the Hub's default `.gitattributes`, or anything from 10 MiB) is a
302 to its content-addressed object, as the Hub redirects to its CDN.
Revisions are `main` and the commit id.

ModelScope: `/api/v1/models/<repo>` (record), `/api/v1/models/<repo>/repo/files`
(`Recursive`, `Revision`, `Root`), `/api/v1/models/<repo>/repo?FilePath=` and
`/models/<repo>/resolve/<rev>/<path>`. Revisions are `master`, the commit id
or its abbreviation; the resolve endpoints also take `main`.

File responses support byte ranges, `HEAD` and validators. Errors have the
sites' shapes: an anonymous request for a repository the Hub does not show is
a 401, with a token a 404 `RepoNotFound`; a missing file is a 404
`EntryNotFound`, an unknown revision a 404 `RevisionNotFound`; ModelScope
answers in its envelope with its own codes.

An anonymous request is the default. `--tokens T1,T2` names the tokens taken
as a Hugging Face login; any other `Authorization` gets the Hub's 401 for a bad
token. An HTTP client carries `Authorization` across a redirect to the same
hostname (whatever the port) and drops it for another one, so an LFS object
refuses a request carrying it (400, as the CDN's signed URLs do) only on a
hostname no LFS redirect was issued from; on the hostname of the resolve that
redirected it takes it. The platform sends a stored token only over https, so the platform's token
path needs `--tls-cert` (see "Over https with a login" below). `--private`
makes every Hugging Face repository need one of the tokens, as a private
repository does: without one it answers as a missing repository does
(401 anonymously). `/api/whoami-v2` answers a token check: the account for a
token in `--tokens`, the Hub's 401 for any other.

`--lfs-listen ADDR` serves LFS files on a second address and redirects to it,
as the Hub redirects to its CDN's host; `--lfs-url URL` is how clients reach
it when that is not `http://ADDR` (`https://ADDR` with `--tls-cert`), and is
required when ADDR listens on every interface (`0.0.0.0:8892`). Without it the
redirect stays on the hub's own address.

`--rate-limit-kib N` caps each file response at N KiB/s, to keep downloads in
flight. `--access-log FILE` (or `-`) writes one JSON line per request, with
the `host` it was sent to and whether it carried a `login`.

Faults: `POST /_fake/faults` with
`{"path": "/api/models/", "status": 429, "retry_after": "5", "count": 3}`
answers the next matching requests (`path` is a prefix, optional) with that
status in the site's error shape; `{"path": "/lfs-files/", "truncate_after":
1048576, "count": 1}` sends the real answer but drops the connection after
that many body bytes. `DELETE /_fake/faults` clears them. The downloader's
one-byte range probe counts as a request, so a cut meant for the transfer
needs one use more. Gated repositories' access requests are not modelled.

## Over https with a login

`cert` issues a certificate for the names and addresses clients reach the hub
(and its LFS address) at, from a CA it creates in the same directory on the
first run and reuses afterwards, so a host that trusts `ca.pem` once trusts
every later certificate from that directory:

```sh
./fake-modelhub cert  --dir /srv/fake-hub-tls --hosts hub.example,192.0.2.10
./fake-modelhub serve --root /srv/fake-hub --listen 0.0.0.0:8890 \
    --tls-cert /srv/fake-hub-tls/cert.pem --tls-key /srv/fake-hub-tls/key.pem \
    --tokens hf_fixture_token --private \
    [--lfs-listen 0.0.0.0:8892 --lfs-url https://hub.example:8892]
```

Both listeners then serve https and the redirect names `https://`. Keep
`ca-key.pem` on the machine that runs `cert`; only `ca.pem` goes to other hosts.

Every server member and every agent node that reads from the hub has to trust
`ca.pem`; they read the system trust store when they start, so restart them
after adding it:

```sh
# Debian, Ubuntu
cp ca.pem /usr/local/share/ca-certificates/fake-modelhub.crt && update-ca-certificates
# RHEL, Rocky, openEuler
cp ca.pem /etc/pki/ca-trust/source/anchors/fake-modelhub.pem && update-ca-trust
```

On the platform, both site rules (Hugging Face and ModelScope) name the hub
with `https://<host>:8890`, since the listener now speaks only https, and the
token is a login for that host (`POST /api/v1/pull/credentials`):

```json
{"host": "hub.example:8890", "secret": "hf_fixture_token"}
```

The login applies to its own host only, so it is the hub's host and port, not
`huggingface.co`. `POST /api/v1/pull/credentials/{id}/test` checks it against
`/api/whoami-v2`. `--private` applies to Hugging Face only; ModelScope
repositories stay public. With `--private`, registering `gpuworks-fixture/tiny-qwen3`
without the login is refused as denied, and with it registers and downloads.
