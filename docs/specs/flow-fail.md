# Spec: flow:fail and the failure output

Status: draft 2026-12-14, agreed in principle with the NBA team. Builds on `docs/specs/workflow-branching.md`.

## Why

A step that refuses a request for a business reason (NBA: `angehalten: letzte Lieferung nicht quittiert`) can only fail today, and the Job's error is then the technical `cmd:exec` wrapper with the tail of the command's output. ldproxy already turns a failed Job whose outputs contain `failure` (`{status, type, detail}`, status 4xx) into that HTTP status with `detail`, sync and async, but a workflow has no way to write it: `WorkflowJobProcessor` writes outputs only after a successful run.

Since 0.9.15 a command can report its reason through `$XTRALINK_OUTPUTS` even when it fails, and `continue_on_error` keeps the workflow going. What is missing is a step that ends the run with a structured failure.

## Example

```yaml
workflows:
  - id: nba-lieferung-planen
    steps:
      - id: plan
        action: cmd:exec
        continue_on_error: true
        cmd: nba-cli deliver plan --base data -p ${parameters.antragsnummer} ...
      - id: abbruch
        if: ${!outputs.plan._ok}
        action: flow:fail
        status: ${outputs.plan.failureStatus ?? null}
        type: ${outputs.plan.failureType ?? null}
        detail: ${outputs.plan.failureDetail ?? outputs.plan._error}
```

```sh
# nba-cli, on a refusal
echo "failureStatus=409" >> "$XTRALINK_OUTPUTS"
echo "failureDetail=angehalten: letzte Lieferung nicht quittiert" >> "$XTRALINK_OUTPUTS"
exit 3
```

## Requirements

### The action

1. New action `flow:fail` with the parameters `status` (optional), `type` (optional) and `detail`. It always fails the step; it never returns outputs.
2. `status` is an integer or a string of decimal digits (`"409"`, since `$XTRALINK_OUTPUTS` values are strings). Null or absent means no status.
3. `type` is a string; null or absent means none. `detail` is a string; null or absent counts as empty.
4. The step error is a typed value `workflows.Failure{Status int, Type string, Detail string}` implementing `error`. Its `Error()` is `detail`, or `flow:fail` if `detail` is empty.
5. A *structured* failure needs `status` in 400–499 and a non-empty `detail`. Anything else is a *technical* failure: `Status` is 0, and a `status` that was given but is invalid (not digits, outside 400–499, or with an empty `detail`) is logged at warn with the step id and the value.
6. `continue_on_error` and `retry_policy` on a `flow:fail` step are validation errors: the step exists to end the run.

### The engine

7. The engine propagates the step error as today, wrapping it with context. Callers find the `Failure` with `errors.As`. A `flow:fail` in a handler step and in one branch of a forking workflow behave like any other failing step there.
8. `flow run` fails with the error as today (non-zero exit); it does not print the failure document separately.

### WorkflowJobProcessor

9. When the workflow error contains a `Failure` with a non-zero `Status`, the processor writes the Job output `failure` = `{"status": <int>, "type": <string>, "detail": <string>}` (`type` omitted when empty) via `backend.SetOutput`, and returns `model.Error(detail)`, so the Job's error is the detail alone. The full wrapped error is logged at info with the job and workflow ids.
10. Without a `Failure`, or with `Status` 0, the result is as today: `model.Error("workflow ... failed: ...")`.
11. Neither case retries: the processor returns `FAILURE`, never `RETRY`, as today.
12. The failure document is built by one function in `lib/jobs` (`FailureOutput(status int, typ, detail string) model.OutputValue`), which the keyed-exclusive rejection (`docs/specs/exclusive-keys.md`) uses too, so both produce the same shape.

### Validation and printing

13. `flow:fail` is registered like the other actions; `flow get` prints it like any step. The load-time template checks of `workflow-branching.md` apply to its parameters.

## Tests

- Action: status as int and as `"409"`; `"409x"`, `"500"`, `"399"` and a valid status with empty detail each give a technical failure plus a warn log; null status gives a technical failure with `detail` as message; empty detail gives the message `flow:fail`.
- Validation: `continue_on_error` or `retry_policy` on `flow:fail` is rejected with the step id.
- Engine: the `Failure` is reachable with `errors.As` through the engine's wrapping, also from a handler step.
- Job processor: a structured failure writes `failure` with the right shape (no `type` key when empty), the Job error is exactly `detail`, and the result is `FAILURE`; a technical failure writes no `failure` output and keeps today's message.
- End to end with the example above against the memory backend: a refused `plan` leaves a FAILED Job with `outputs.failure.status` 409; a successful `plan` skips `abbruch`.

## Docs

- README: `flow:fail` in the action list, with the example.
- `docs/specs/workflow-branching.md`: link to this spec from the `continue_on_error` section.

## Out of scope

- Fields beyond `status`, `type` and `detail` (e.g. `title`, `instance`).
- Writing a failure document from any action other than `flow:fail`.
