# Schema repository kit

A starting point for a team's schema repository. Copy this directory into a
new repo.

```
schemas/                               the schema tree (avro-git-registry check)
  orders/OrderPlaced/OrderPlaced-1.0.avsc
  orders/OrderPlaced/OrderPlaced-1.1.avsc
  orders/OrderShipped/OrderShipped-1.0.avsc
scripts/check-immutable.sh             released files are never edited
.github/workflows/schemas.yml          PR checks + bundle release on merge
```

## What CI does

On every pull request:
1. `avro-git-registry check schemas` applies all load rules (L1–L14).
2. `scripts/check-immutable.sh origin/<base> schemas` fails if a released
   `.avsc` is modified, renamed or deleted. The only allowed deletion is
   retiring a whole major together with its `.retired` marker.

On every merge to `main`, it releases `bundle-v<N>` with:
- `schemas-bundle.tar.gz`: the schema tree plus `manifest.txt`;
- `manifest.txt`: one line per schema: fingerprint, header hex, path.

Protect `main` (require the workflow, no direct pushes).

## Making a change

- **New field:** copy the latest minor to the next minor (`1.1` → `1.2`) and
  append the field at the end, with a default.
- **Anything else:** start a new major (`2.0`) with namespace `….v2`.
- **Retire an old major** (at most 2 live): delete all its files and add
  `<EventName>-<major>.retired` in the same PR.

Check locally before pushing:

```sh
avro-git-registry check schemas
avro-git-registry diff schemas/orders/OrderPlaced/OrderPlaced-1.1.avsc \
                       schemas/orders/OrderPlaced/OrderPlaced-1.2.avsc
```
