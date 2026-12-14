# Spec: structured files and file content as a value

Status: draft 2026-12-14, agreed in principle with the NBA team.

## Why

Two gaps between workflow values and files:

- A worker step has to hand a process's inputs to a command unchanged: which inputs were given, their types and values. `pkg:write_file` refuses a structured `content`, and composing JSON in a template string breaks on quotes. The NBA workaround passes the inputs as JSON text and forbids `"` and `\` in text inputs.
- A step has to return a file's content as a value (NBA: the `AX_NBAQuittierungsergebnis` XML as an output of a sync process). `pkg:read_json` reads only JSON objects, and `$XTRALINK_OUTPUTS` only single-line strings.

## Example

```yaml
jobs:
  - kind: oap:NbaProfilAendern:execute
    workflow: nba-profil-aendern
    parameters:
      antragsnummer: ${parent.inputs.antragsnummer}
      eingaben: ${parent.inputs}

workflows:
  - id: nba-profil-aendern
    parameters:
      - { name: antragsnummer, required: true }
      - { name: eingaben, required: true }
    steps:
      - id: eingaben
        action: pkg:write_file
        pkg: internal
        path: ${parameters.antragsnummer}/eingaben.json
        format: json
        content: ${parameters.eingaben}
      - action: cmd:exec
        cmd: nba-cli deliver profile update --base data -i ${outputs.eingaben.path}
        # since 2026-12-14, pkg:write_file outputs the path relative to the package,
        # so the command has to resolve it against the package's mirror

  - id: nba-quittierung
    steps:
      # ... confirm writes the result
      - id: ergebnis
        action: pkg:read_file
        pkg: public
        path: ${parameters.antragsnummer}/ausgang/${parameters.auftragsnummer}/quittierungsergebnis.xml
```

The job definition then maps `ergebnis: ${outputs.ergebnis.content}`.

## Requirements

### pkg:write_file format

1. `pkg:write_file` gets an optional parameter `format`, either `json` or `yaml`. Any other value is an error naming the allowed ones.
2. Without `format` the action behaves as today. The error for a structured `content` mentions `format` as the way to write it.
3. With `format`, `content` may be any value (object, list, string, number, boolean, null) and is serialized as a whole. A string becomes a JSON or YAML string, not raw text, and `null` stays `null`.
4. `json`: two-space indentation, no HTML escaping (`<`, `>` and `&` stay as they are), trailing newline. Object keys are sorted, which `encoding/json` does for maps, so the same content gives the same file.
5. `yaml`: `gopkg.in/yaml.v3` (already a dependency) with two-space indentation. Keys are sorted as yaml.v3 does for maps. A whole float64 within ±2^53, which is how a number from JSON job inputs arrives, is written as an integer, also inside maps and lists: yaml.v3 would write 1000000 as `1e+06`, which a YAML 1.1 reader takes for a string. Other floats are written as they are.
6. Values are written as they arrive. A whole-value placeholder keeps its type (`workflow-branching.md` rule 17), so `${parameters.eingaben}` writes the map itself. An input that was not given is absent from the map, and so from the file.
7. Everything else is unchanged: FS/S3 packages only, the local mirror must exist, the path stays inside the mirror, parent directories are created, an existing file is overwritten, the output is `path`.

### pkg:read_file

8. New action `pkg:read_file` with the parameters `pkg`, `path` and `maxSize` (optional, integer bytes, default 1048576). It reads a text file from the package's local mirror and returns `content` as a string.
9. The package must have a local mirror (`pkg.RequireLocalMirror`) and the path must stay inside it (`mirrorPath`), as for `pkg:read_json`. Any package type is allowed, since nothing is written.
10. A file larger than `maxSize` fails the step with the file's size and the limit, without reading it whole. `maxSize` that is not a positive integer is an error.
11. The content must be valid UTF-8; otherwise the step fails, since it is meant for text and a binary file as a JSON string would be corrupted. A leading UTF-8 BOM is dropped; line endings are kept.
12. A missing file fails the step, as for `pkg:read_json`; with `continue_on_error` that becomes data.

### Validation and printing

13. `format` and `maxSize` go through the load-time checks like other parameters; `flow get` prints them like any parameter.

## Tests

- `pkg:write_file` with `format: json`: a nested map with a missing key, `null`, a string with quotes and backslashes, `<&>` and a number such as 1000000 round-trip through `json.Unmarshal` to the same value; the output is indented, keys sorted, with a trailing newline. The same with `yaml` through `yaml.Unmarshal`.
- `format: json` with a plain string content writes a JSON string. An unknown `format` fails with the allowed values. Without `format`, structured content still fails and the message mentions `format`.
- Job processor end to end: `eingaben: ${parent.inputs}` with an input not given; the written file lacks that key.
- `pkg:read_file`: reads a file; over `maxSize` fails with size and limit; invalid UTF-8 fails; BOM dropped; missing file fails; a path escaping the mirror fails; bad `maxSize` fails; reads from a GIT or OCI package mirror.

## Docs

- README: `format` under `pkg:write_file`, and `pkg:read_file` in the action list next to `pkg:read_json`.

## Out of scope

- Reading a file as structured data other than a JSON object (`pkg:read_json` covers that).
- Base64 or other encodings for binary files.
- Integers beyond 2^53, which lose precision as JSON numbers before they reach the action.
