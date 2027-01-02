# baseplate.go (trimmed, fork-local)

Local copy of `github.com/SigNoz/baseplate.go` **v0.0.2** (upstream #14200,
which moved alerting expression evaluation onto `baseplate.go/expr`).

Why a local copy instead of the published module:

- The fork pins Go **1.25.7** (`forks/signoz.yaml` → `validation.toolchain.go`,
  and `go.mod`'s `go` directive). Published `baseplate.go` v0.0.1/v0.0.2
  declare `go 1.27.0` and require `k8s.io/apimachinery v0.37.2`,
  `k8s.io/kube-openapi` and `sigs.k8s.io/structured-merge-diff/v7` — pulled in
  only by its `kyaml`/`cobraenv` packages, which signoz does not import.
  Those requirements lift the whole module graph to Go 1.26/1.27.
- signoz imports only `baseplate.go/expr` (plus its internal use of
  `baseplate.go/errors`). Those packages need nothing beyond stdlib and
  `expr-lang/expr` (which declares `go 1.18`).

Contents are taken from v0.0.2 for `expr/` (incl. `expr/patcher`), `errors/`
and `LICENSE`, with three Go-1.27-only constructs lowered to Go 1.25.7:

- `expr/source.go`: `file.Error{From: …, To: …}` → `file.Error{Location:
  file.Location{From: …, To: …}}` (promoted fields as composite-literal keys
  are a Go 1.27 language change).
- `errors/astype.go` + `errors/{base,errors,exception}.go`: stdlib
  `errors.AsType[E]` (added in Go 1.26) → the local `asType[E]` polyfill.
- `go.mod`: `go` directive lowered to 1.25.7 and dependencies trimmed to what
  these packages use (`expr-lang/expr v1.17.8`, `testify v1.12.1`).

When upstream's `baseplate.go` lowers its `go` directive (or the fork moves its
Go pin to 1.27+), drop this directory and put back the plain
`require github.com/SigNoz/baseplate.go vX.Y.Z`.
