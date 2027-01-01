# Gates por stack

O Kluzo não detecta a stack (ADR 0031, decisão 4): o projeto declara a régua dele em `gates` no `.kluzo/kluzo.yaml`. Cada gate é um comando que sai com código diferente de zero quando falha. Os arquivos da régua (`.golangci.yml`, `Makefile`, configuração de cobertura) não são protegidos por padrão: fora de `protected_paths`, o agente os edita sem proposta.

**Só o exemplo de Go é verificado** (é o que o próprio Kluzo usa). Os outros são pontos de partida **não verificados**: confira os comandos e as versões no seu projeto.

## Go (verificado)

```yaml
gates:
  - name: lint
    run: "golangci-lint run"          # .golangci.yml: govet, errcheck, gocyclo, dupl…
    fast: true
  - name: test
    run: "go test -race -coverprofile=cover.out ./..."
    timeout: 15m
  - name: coverage
    run: "go tool cover -func=cover.out | awk '/^total/ {gsub(/%/,\"\",$3); exit ($3 < 80)}'"
  - name: sast
    run: "gosec ./..."
  - name: deps
    run: "govulncheck ./..."
  - name: secrets
    run: "mkdir -p reports && gitleaks git --redact --no-banner --exit-code 0 --log-opts=\"$KLUZO_BASE_SHA..HEAD\" --report-format sarif --report-path reports/secrets.sarif"
    report: reports/secrets.sarif
    format: sarif                     # só o diff do nó; ver docs/contracts/gates.md
```

Complexidade e duplicação vêm do `golangci-lint` (`gocyclo` e `dupl` em `.golangci.yml`).

## Outras stacks (não verificado)

| Stack | Lint | Cobertura | Complexidade | Duplicação | SAST | Dependências | Segredos |
|---|---|---|---|---|---|---|---|
| Node/TypeScript | `eslint .` | `vitest run --coverage` (limite em `coverage.thresholds`) | regra `complexity` do ESLint | `jscpd src` | `semgrep --error` | `npm audit --audit-level=high` | `gitleaks detect` |
| Python | `ruff check .` | `pytest --cov --cov-fail-under=80` | `radon cc -n C src` ou regra `C901` do ruff | `pylint --disable=all --enable=duplicate-code` | `bandit -r src` | `pip-audit` | `gitleaks detect` |
| Rust | `cargo clippy -- -D warnings` | `cargo llvm-cov --fail-under-lines 80` | lint `cognitive_complexity` do clippy (`clippy.toml`) | `jscpd src` | `cargo audit` (avisos) e `semgrep --error` | `cargo deny check` | `gitleaks detect` |
| Java | `mvn checkstyle:check` | `mvn verify` com regra do JaCoCo | regra `CyclomaticComplexity` do Checkstyle | `mvn pmd:cpd-check` | `mvn spotbugs:check` | `mvn org.owasp:dependency-check-maven:check` | `gitleaks detect` |

## Complexidade com supressão proibida

O Kluzo transforma uma supressão de lint nova em finding `blocking` (ADR 0020). Um gate de complexidade sem saída por supressão, com limite apertado, empurra o agente a reescrever código que já funciona ou a travar a tentativa. Um gate de complexidade com supressão proibida pede **limite folgado**: escolha um valor acima do pior caso atual do código (por exemplo, `gocyclo` com `min-complexity: 30` quando o maior hoje é 22) e baixe-o aos poucos, em uma issue própria.
