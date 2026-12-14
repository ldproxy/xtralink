# Workflow branching

Workflows can decide per step whether it runs, treat a failure as data, and compute values from earlier outputs, so scripts only do the actual work and the decisions are visible in the config.

## Example

```yaml
workflows:
  - id: upgrade
    parameters:
      - { name: version, required: true }
      - { name: applied, default: "" }
    steps:
      - id: compare
        action: semver:compare
        version: ${parameters.version}
        than: ${parameters.applied}
      - id: upgrade
        if: ${outputs.compare.newer}
        continue_on_error: true
        action: cmd:exec
        cmd: ./apply-upgrade ${parameters.version}
      - id: result
        action: outputs:set
        tried: ${parameters.version}
        result: "${outputs.upgrade._skipped ? 'skipped' : outputs.upgrade._ok ? 'success' : 'failure'}"
        applied: "${outputs.upgrade._ok ? parameters.version : parameters.applied}"

jobs:
  - kind: upgrade
    workflow: upgrade
    exclusive: true
    carryOutputs: [tried, result, applied]
    parameters:
      version: ${parent.inputs.version}
      applied: ${parent.inputs._previous.outputs.applied}
    outputs:
      tried: ${outputs.result.tried}
      result: ${outputs.result.result}
      applied: ${outputs.result.applied}
```

## Requirements

### Reserved step outputs

1. Output names starting with `_` are reserved for the engine, like the `_previous` input key.
2. Every step that is reached gets three reserved outputs on each of its output sets:
   - ran and succeeded: `_ok: true`, `_skipped: false`, `_error: null`
   - ran and failed under `continue_on_error`: `_ok: false`, `_skipped: false`, `_error: <message>`
   - skipped by `if`: `_ok: null`, `_skipped: true`, `_error: null`
3. A step whose action halts (0 output sets) still ends its branch; there is nothing to attach outputs to.
4. An action returning an output whose name starts with `_` is an error, so actions can't spoof the reserved ones.

### `if`

5. `if` is a step field (like `id`, `retry_policy`), not an action parameter. Its value is a template.
6. It must resolve to `true`, `false` or null. Null and `false` skip the step; anything else (including the string `"false"`) is an error naming the step.
7. A skipped step does not run its action or resolve its parameters. The branch continues once, with only the reserved outputs for that step.
8. Works the same in handler steps.

### `continue_on_error`

9. `continue_on_error: true` is a step field. When the action fails after all retries of its `retry_policy`, the step produces one output set with the reserved failure outputs and the branch continues. It is logged at warn level with the error.
10. Without it, failures behave as today.
11. Parameter resolution errors (e.g. a typo in a template path) are not caught by `continue_on_error`; they are config errors and fail the run.

To end the run with a structured failure after a step failed under `continue_on_error`, use `flow:fail` (s. [flow-fail.md](flow-fail.md)).

### Template expressions

12. Inside `${...}` the grammar is: dotted paths, quoted strings (`'…'` or `"…"`, backslash escapes the quote and itself), `true`, `false`, `null`, `!x`, `a ?? b`, `c ? a : b`, and parentheses. Precedence from tight to loose: `!`, `??`, `?:` (right-associative, so `a ? b : c ? d : e` nests in the else branch). No comparisons or arithmetic; those belong in actions like `semver:compare`.
13. The placeholder scanner must handle `}` inside quoted strings.
14. Conditions (`if`, the left of `?`, the operand of `!`) follow rule 6: bool or null, null counts as false.
15. `a ?? b` yields `b` when `a` is null or missing. `false`, `0` and `""` are kept.
16. Missing paths:
    - A bare path `${outputs.x.y}` with a missing key stays an error, as today.
    - A path used as a condition or on the left of `??` resolves to null when the key is missing. This is what lets `${outputs.upgrade._ok ? … }` work without fallbacks.
    - In both cases, walking into a non-object (e.g. `parameters.version.x` on a string) stays an error.
17. A whole-value placeholder keeps the type of its result (as today); embedded placeholders are stringified. Null stringifies as an empty string.
18. The same engine resolves job definition `parameters` and `outputs` mappings, so expressions work there too (no extra code expected, but test it).

### Validation at load time

19. Every path starting with `outputs.<id>` in a step's parameters or `if` must name a step earlier in the same list. Handler steps may only name earlier handler steps of the same handler. This catches the typo that rule 16 would otherwise turn into a silent `false`.
20. Expressions are parsed at load time; syntax errors fail validation with the step id.
21. `if` and `continue_on_error` of wrong type (non-template, non-bool) fail validation.

### `outputs:set`

22. New action `outputs:set`: its resolved parameters become its outputs as-is (one output set). No other behavior.
23. A parameter name starting with `_` is a validation error. Step fields (`id`, `action`, `if`, `continue_on_error`, `retry_policy`) can't be output names, since they are never parameters.

### `$XTRALINK_OUTPUTS` in `cmd:exec`

24. `cmd:exec` creates an empty temp file per attempt, passes its path in the env var `XTRALINK_OUTPUTS` (added to the inherited environment), and removes it afterwards.
25. After the command exits, each non-empty line `name=value` becomes an output (split at the first `=`, value kept verbatim as a string, later lines win). Names must match `[A-Za-z][A-Za-z0-9_]*`; a leading `_` or any other malformed line fails the step with the line number.
26. Outputs are read on failure too, and under `continue_on_error` they appear next to the reserved failure outputs. Without `continue_on_error` they are discarded with the failed step.
27. Multi-line values are out of scope.

### `semver:compare`

28. Next to `order`, output the booleans `older`, `olderOrEqual`, `equal`, `newerOrEqual`, `newer`. An empty `than` stays `newer` (so `newerOrEqual` is true too).

### Printing

29. `flow get` prints `if` and `continue_on_error` like the other step fields.

## Docs

- Rewrite `docs/examples/upgrade.md` to the example above. The script becomes a plain `apply-upgrade` that succeeds or fails at random and writes nothing; `reset` and `pkg:read_json` steps go away (the action stays). Rerun it end-to-end against Redis (`redis/redis-stack-server:7.4.0-v0` on port 6391, stopped afterwards) and replace the results table.

## Tests

- Expression parser: precedence, right-associative ternary, quotes with `}` and escapes, syntax errors, strict condition typing, `??` keeping `false`/`""`, missing-key rules per position (rule 16), type preservation.
- Engine: skipped step outputs and branch continuation; `if` in handlers; `continue_on_error` with and without retries; resolution error not swallowed; reserved outputs on every set of a forking step; action returning `_x` rejected.
- Validation: unknown/later step ids in `outputs.*`, handler scoping, expression syntax, field types, `_` names in `outputs:set`.
- `cmd:exec`: outputs file parsed, malformed and `_` lines rejected, outputs on failure under `continue_on_error`, env var inherited alongside the existing environment.
- `semver:compare`: the five booleans across older/equal/newer and empty `than`.
- Job processor: ternary in a job definition `outputs` mapping.

## Out of scope

- Comparison and arithmetic operators, functions like `case()`.
- Typed or JSON values from `$XTRALINK_OUTPUTS`.
- Exposing `${outputs}` to handlers.
