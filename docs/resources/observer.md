---
page_title: "manifestit_observer Resource - ManifestIT"
subcategory: ""
description: |-
  No-op resource that activates the ManifestIT observer lifecycle.
---

# manifestit_observer (Resource)

A no-op resource whose only purpose is to trigger the provider `Configure()` call, which fires the `open` event and starts the watcher subprocess.

The `closed` event fires when terraform itself exits — after **all** resources across all providers finish. No `depends_on` required.

## Terraform state identification 

Both lifecycle payloads carry `state_bucket` and `state_key` so Manifest can map
each run to one state object, even when the same provider block and API key are
copied across roots. Set them explicitly in the provider block (recommended), or
set `detect_state = "true"` to read them from the initialized S3 backend in
`$TF_DATA_DIR` (default `.terraform`). Detection resolves non-default workspaces
as `<workspace_key_prefix or "env:">/<workspace>/<key>`, supports only the `s3`
backend, and reads no credentials. Explicit values always win.

`closed` means the process ended, not that apply succeeded.

## Example Usage

```terraform
resource "manifestit_observer" "this" {}
```

## Schema

### Read-Only

- `id` (String) — Static identifier, always `"manifestit-observer"`.
