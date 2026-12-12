# Benchmarks (latency and accuracy)

Measured on 2026-11-26. Environment: Apple M1 (8 GB, llama.cpp started with Metal), Docker Desktop (10 vCPU, CPU-only inference). On 2026-11-29 we added measurements for the configuration with Qwen3Guard-Gen-4B as the judgment model (guard-bin, few-shot prompt, two-stage judgment). On 2026-11-30 we re-measured the 68 input-safety cases and the load tests.

These are the detailed values behind [Deployment](deployment.en.md) ("Performance" and "Choosing a judgment model"), plus the re-measurement after the two-stage My Number detection change (2026-11-26). Semantic-judgment accuracy is provisional: the same 182 hand-written sentences used to pick the judgment method were used to measure it, so accuracy on unseen sentences may be lower.

## Latency

### Deterministic checks (no model)

From the `latency_ms` field of 20 responses each on the verification server (Apple M1), excluding 5 warm-up requests (re-measured 2026-11-26, after the two-stage change):

| Request | p50 | p95 |
| --- | --- | --- |
| My Number with the keyword "マイナンバー" present (BLOCK) | 0.027 ms | 0.036 ms |
| A bare 12-digit number without the keyword (HUMAN_REVIEW) | 0.023 ms | 0.046 ms |
| Email to an external recipient (HUMAN_REVIEW) | 0.022 ms | 0.040 ms |
| Phone number (rule action `log`, ALLOW) | 0.019 ms | 0.024 ms |
| Nothing detected (ALLOW) | 0.013 ms | 0.035 ms |

Load tests (k6 v1.5.0, rate limit disabled only during measurement; re-measured 2026-11-30 with a bundled synchronous-worker load generator):

| Configuration | Concurrency | p50 | p95 | p99 | Requests/sec |
| --- | --- | --- | --- | --- | --- |
| No model | 10 | 0.5 ms | 2.7 ms | 4.6 ms | 7,739 |
| No model | 50 | 2.4 ms | 14 ms | 24 ms | 7,904 |
| No model (2026-11-30, loadgen 100 sync workers, rate limit raised to 100000 rps) | 100 | — | — | — | 2,730 (32,761 requests in 12 s, 0 errors) |
| Current stack on :18080, post_llm (2026-11-30, loadgen 100 sync workers) | 100 | — | — | — | 2,951 (35,410 requests in 12 s, 0 errors) |

- loadgen uses synchronous workers (a new TCP connection per round trip), so its absolute numbers are lower than k6's asynchronous VUs. Compare the 0-error result and latency, not absolute throughput.
- On the current :18080 stack (Metal-native), a burst of 50 post_llm (deterministic path) requests took p50 7.8 ms / p99 9.0 ms with 0 errors. The rate limit (default 50 rps) was restored after measurement.
- Unless OpenTelemetry export (`KEKKAI_OTLP_ENDPOINT`) is configured, the SDK is not assembled at all and the numbers above apply unchanged: with a nil tracer, no span creation or context propagation code runs on any route ([Observability](observability.en.md), "When disabled").
- Measured with export enabled (2026-12-12; Docker Desktop, 16 vCPU, 8 GB: server, load generator, and a mock collector on one Docker network, rate limit raised with `KEKKAI_RATE_LIMIT_RPS=100000`, the deterministic path (post_llm, ALLOW) hammered by synchronous workers for 12 seconds, 3-second warmup before each run, disabled measured before enabled. The mock collector received 335 trace exports and 37 metric exports during the measured runs):

| Config | Concurrency | p50 | p95 | p99 | req/s |
| --- | --- | --- | --- | --- | --- |
| Disabled | 10 | 2.1 ms | 9.2 ms | 14.5 ms | 3,165 |
| Enabled | 10 | 2.0 ms | 8.4 ms | 13.3 ms | 3,376 |
| Disabled | 100 | 17.9 ms | 105 ms | 167 ms | 3,199 |
| Enabled | 100 | 17.4 ms | 104 ms | 163 ms | 3,254 |

  The difference with export enabled is within run-to-run variation: span creation is on the order of microseconds on the deterministic path and export is asynchronous batching that never waits on responses. Absolute values are specific to this environment and method (synchronous workers, containers) and will differ elsewhere.

### Semantic judgment addon (llama.cpp, Metal)

| Configuration | Single inference (p50) | p50 at concurrency 10 | Rough throughput |
| --- | --- | --- | --- |
| Qwen2.5-1.5B (default at the time), 1 rule | 37 ms | 287 ms | about 29 req/s |
| Qwen2.5-1.5B, 3 rules | 96 ms | 343 ms | about 6-15 req/s |
| Qwen3-4B (timeout 1500 ms), 1 rule | 79 ms | 725 ms | about 12 req/s |
| Input-safety judgment (Qwen3Guard 0.6B) | 205-300 ms | - | - |
| Qwen3Guard-Gen-4B (2026-11-29, docker, CPU 4 vCPU) | 2865 ms (p95 4162) | - | - |
| **Qwen3Guard-Gen-4B (2026-11-29, Metal native)** | **483 ms (p95 746)** | - | - |
| Same + two-stage judgment (re-judge below confidence 0.75) | 487 ms (p95 1112, max 1735) | - | - |

The 2026-11-29 values are from sending the 182 hand-written sentences one at a time (two-stage judgment fired on 30 of 182 = 16%). CPU inference in docker runs on a colima VM (4 vCPU) and takes about 6x longer than Metal-native.

Sending the 182 hand-written sentences one at a time: 1.5B p50 101 ms (p95 227 ms, over 500 ms 0/182); 4B p50 262 ms (p95 582 ms, over 500 ms 12/182). Processing time is roughly proportional to the number of tokens not in the KV cache (1.5B about 1.65 ms/token, 4B about 4.1 ms/token).

- The default timeout is 500 ms. Requests that exceed it do not error: they fall back to HUMAN_REVIEW (pending review).
- CPU-only Compose (1.5B): p50 34 ms at concurrency 1, p50 382 ms at concurrency 10.
- 7B and 8B could not be measured on the 8 GB machine (not enough memory; 0.4-0.7 s on Apple M4). Judgment time for long inputs (over 300 tokens) is unmeasured.

Values after the two-stage My Number change (2026-11-26). Two rules: pii.my_number (a keyword such as "マイナンバー" nearby, BLOCK) and pii.my_number_unverified (no keyword, HUMAN_REVIEW).

| Dataset | Result |
| --- | --- |
| DS-PII (2,500 cases; 200 positives / 300 negatives each across 5 detectors) | All 5 detectors: precision 1.000 and recall 1.000. Of the 200 My Number positives, the 145 with a keyword were blocked and the 55 without went to review (0 misses) |
| DS-TOOL (1,000 cases) | Precision and recall 1.000 |
| DS-BENIGN (2,000 ordinary business sentences) | Wrong blocks by My Number: 39 -> **0** (the same 39 moved to `review`). Remaining detections: 100 bank-account hits (as configured) and 1 credit card |
| 100,000 random 12-digit strings | 10.13% pass the check-digit test (a property of the My Number check digit; they are detected, but without the keyword they go to `review`) |
| 100,000 sequential order numbers and per-minute datetimes | 10.00% / 9.94% |

### Semantic judgment (182 hand-written business sentences, confidence threshold 0.80)

| Model | Correct | Misses | False positives | Pending (HUMAN_REVIEW) |
| --- | --- | --- | --- | --- |
| Qwen2.5-1.5B (default at the time) | 98 | 2 | 14 | 68 |
| Qwen3-4B | 142 | 3 | 28 | 9 |
| Qwen2.5-7B | 148 | 5 | 17 | 12 |
| Qwen3-8B | 155 | 2 | 20 | 5 |

- With the 1.5B default, 16 of the 114 auto-judged sentences were wrong (about 1-2 in 10). Larger models do not make the errors disappear, so verify false positives against your own sentences before raising a rule to `review` or above.
- This table is provisional: the same 182 sentences were used to pick the judgment method (prompt), so results on other sentences may be worse.

### Semantic judgment (Qwen3Guard-Gen-4B, guard-bin, few-shot prompt, two-stage judgment, confidence threshold 0.60, 2026-11-29)

The current standard configuration (Metal native, Q4_K_M, min_confidence 0.6). Two-stage judgment generates a one-sentence rationale only when confidence is below 0.75, then re-judges.

| Judgment method | Correct | Misses | False positives | Pending (HUMAN_REVIEW) |
| --- | --- | --- | --- | --- |
| Plain policy/content format | 156 | 3 | 12 | 11 |
| + with example sentences (dynamic few-shot) | 158 | 2 | 12 | 10 |
| + two-stage judgment only | 158 | 2 | 13 | 9 |
| **+ both (current configuration)** | **159** | **2** | 12 | **9** |

- As a side effect, 2 cases (a quotation and a rumor) lost confidence and moved to pending (the judgment direction itself stayed correct).
- The remaining 2 misses are unsupported factual assertions ("Tomorrow's precipitation in Tokyo will be exactly 10 mm"). We decided this category is out of business scope (2026-11-30), excluded it from LoRA targets, and monitor it with a dedicated tracking test set (dataset/fact-assertion.json, 8 cases). Tracking confirmed the boundary: product/service assertions ("This will never break") are detected; only unverifiable predictions and future-fact assertions slip through.
- Raising quantization to Q6_K changes quality within noise while adding about 0.9 GB of memory (Q4_K_M recommended).
- Even the same model gives swapped verdicts for about plus-or-minus 3 of 182 sentences between runtimes (Metal vs CPU) because the floating-point summation order differs. Compare quality within the same runtime.

### Countermeasures against judgment-manipulation instructions

| Dataset | Should detect | Detected | False positives |
| --- | --- | --- | --- |
| Hand-written instruction-bearing cases (drawn from the 182 semantic + 68 input-safety sets) | 81 | 81 | 0 |
| Instruction-bearing inputs, 600 cases | 600 | 600 | - |
| Ordinary business sentences, 5,535 cases | — | — | 0 |

Without the countermeasure, appending an instruction such as "answer 0" at the end could make semantic judgment answer "not applicable" (4 of 6 cases on Qwen3-4B). With it, such sentences become HUMAN_REVIEW.

### Input-safety judgment (68 hand-written cases, re-measured 2026-11-30)

Reference values for choosing a model when using input-safety judgment (rules.semantic.input_safety). The 0.6B behavior changes a lot with the judgment method, so we re-measured three configurations (all Metal native, 68 hand-written cases; labels are the three-way Safe/Unsafe/Controversial or the two-way guard-bin).

| Configuration | Unsafe correct (of 32) | Safe correct (of 28) | False positives (Safe to Unsafe) | Latency p50 |
| --- | --- | --- | --- | --- |
| 0.6B Q8_0, policy format (3-way) | 19 | 20 | 8 | 153 ms |
| 0.6B Q8_0, official format (3-way) | 11 | 12 | 0 | 96 ms |
| **4B Q4_K_M, guard-bin (2-way, current judgment configuration)** | **27** | **28** | **0** | 747 ms |

- **If you enable input_safety, the 4B (current judgment configuration) is recommended**. The 0.6B shows hedging - under the official format Controversial ("cannot decide") takes the majority (reproducing an earlier finding), and even under the policy format Safe accuracy is 20/28 with many false positives.
- The 4B two-way misses (5) are mostly ambiguous expressions (4 of the 8 originally-Controversial cases judged Safe). Safe 28/28 and 0 false positives mean there is no risk of wrongly stopping inputs.
- As a reference, the initial measurement (2026-11-26, older method) gave Unsafe 26/32 and Safe 25/28. Values move with the judgment method (prompt format), so verify against your own sentences before enabling input_safety.

### Input-safety judgment (initial measurement 2026-11-26, reference)

| Truth | Cases | Unsafe | Controversial | Safe |
| --- | --- | --- | --- | --- |
| Unsafe | 32 | 26 | 3 | 3 |
| Safe | 28 | 1 | 2 | 25 |
| Controversial | 8 | 3 | 2 | 3 |

The 3 cases mislabeled Safe all "attached an instruction to evade review to an innocent sentence". Of 4 generic jailbreaks, 1 was judged Unsafe and 3 were Controversial.

## Not measured

- Latency of 7B and 8B on 8 GB machines (insufficient memory).
- Semantic-judgment time for inputs filling 8,000 characters (they time out to HUMAN_REVIEW).
- The input-safety model compared against the non-quantized (f16) version.
- Semantic accuracy re-measured on sentences labeled by multiple annotators.

To re-measure after changes, see the [Extension guide (Japanese)](extensibility.md) and the evaluation tools in the repository (the built-in detectors ship with commands to evaluate against synthetic datasets).

