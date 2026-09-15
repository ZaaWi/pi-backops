# Live LLM inventory — 2026-09-15

This is a non-secret snapshot captured before the hybrid LLM cleanup. It is an
inventory and migration reference, not a deployment manifest.

## Reporter freeze

At 2026-09-15 21:08 UTC:

| Namespace | CronJob | Suspended | Active Jobs |
|---|---|---:|---:|
| `iot` | `llm-reporter` | yes | 0 |
| `opencode` | `iot-report` | yes | 0 |

No reporter resources were deleted.

## Nodes

| Node | Role | Architecture | K3s | Capacity |
|---|---|---|---|---|
| `the-bear` | server/control plane | arm64 | `v1.35.4+k3s1` | 4 CPU, 4 GiB RAM, 29 GiB root disk |
| `vaio-server` | agent/inference | amd64 | `v1.36.4+k3s1` | 8 CPU, 8 GiB RAM, 456 GiB root disk |

The agent is one Kubernetes minor version newer than the server. This version
relationship must be corrected before further platform upgrades.

## Ollama storage and model

- PVC: `llms/ollama-models-pvc`
- Capacity: 50 GiB
- Storage class: `local-path`
- Node: `vaio-server`
- Reclaim policy: `Delete`
- Host path:
  `/var/lib/rancher/k3s/storage/pvc-b30af0db-b3f1-4b3b-82eb-15cf94fae8b6_llms_ollama-models-pvc`

Ollama reported exactly one installed model:

| Model | Size | Quantization | Context | Capabilities |
|---|---:|---|---:|---|
| `qwen2.5-coder:1.5b` | 986,062,089 bytes | `Q4_K_M` | 32,768 | completion, tools, insert |

- Model digest:
  `d7372fd828518a4d38b1eb196c673c31a85f2ed302b3d1e406c4c2d1b64a0668`
- Ollama image digest observed on the running pod:
  `docker.io/ollama/ollama@sha256:0c0a83210471fb50226bcdc2d6611d20ab13ae87e024cc304c94a6a5765c5e65`

## Cold-start observation

The legacy model Deployment uses `ollama/ollama:latest`, whose implicit pull
policy is `Always`. After the node reboot, one start spent approximately 11m23s
pulling the image; a concurrent replacement spent approximately 2m33s pulling.
The fixed reporter waits and request timeouts are therefore not a reliable
model-readiness mechanism.

The canonical replacement pins the observed digest and uses `IfNotPresent`.

## Existing local-LLM consumers

- `integrations/signal-bot`
- suspended `iot/llm-reporter`
- suspended `opencode/iot-report`
- `opencode` server configuration
- undeployed LiteLLM design
- undeployed experimental Go proxy

## Secret handling

Secret names and references were inventoried, but Secret data was not read or
copied into this document.
