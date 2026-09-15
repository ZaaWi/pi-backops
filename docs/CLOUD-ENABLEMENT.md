# Cloud lane enablement plan

This is a reviewed plan, not an enabled deployment. The live gateway currently
has no OpenRouter or NVIDIA provider key and its NetworkPolicy has no Internet
egress.

## Gates before any cloud request

1. Decide which data classes may leave the lab. `local-private` is permanently
   local-only; it must not have a cloud fallback.
2. Create separate provider credentials out of band and store them in a
   `gateway/litellm-keys` Secret through the cluster's Sealed Secrets workflow.
   Never commit plaintext keys or paste them into chat.
3. Choose exact model IDs from the provider's current model catalog. Do not
   rely on mutable “latest” or an unreviewed free-model alias for important
   work.
4. Set provider-side spending, model/provider allowlists, and privacy controls.
   For OpenRouter, review provider logging and enable ZDR/data-collection
   restrictions appropriate to the request class.
5. Add authenticated client identities and budgets at the gateway before
   opening Internet egress.
6. Apply a reviewed NetworkPolicy that permits DNS, canonical local Ollama, and
   HTTPS to public provider addresses while excluding private and cluster CIDRs.
7. Server-side dry-run the overlay, test cloud-only and provider-failure cases,
   then enable one alias at a time.

## Proposed aliases

| Alias | Route | Policy |
|---|---|---|
| `local-private` | Ollama only | Never leaves the lab |
| `local-fast` | Ollama only | Small/short local tasks |
| `cloud-free` | OpenRouter free router | Experimental, rate-limited, explicit opt-in |
| `cloud-nvidia` | One approved NVIDIA NIM model | Explicit opt-in, budgeted |
| `hybrid-general` | Approved cloud route, then a documented fallback | Never used for private data |

The cloud aliases should be added in a separate overlay after the gates pass;
they are intentionally absent from the base Kustomization. Keep the base
manifest local-only so a routine `make apply-all` cannot open egress.

## Provider notes

OpenRouter documents `openrouter/free` as a router over currently available
free models, so availability and rate limits can change. For sensitive requests,
use an explicit model/provider selection and request-level ZDR/data-collection
constraints rather than treating “free” as a privacy guarantee. NVIDIA NIM model
IDs should be selected from the current API catalog at enablement time.

## Rollback

Rollback is a reversible manifest change: remove the cloud overlay, restore the
local-only NetworkPolicy, and remove provider keys from the runtime Secret.
Do not delete the local model PVC or the base gateway Secret as part of a cloud
rollback.
