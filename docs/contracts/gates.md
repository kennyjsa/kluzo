# Contrato dos gates com verificadores externos

Gates são configuração do projeto (`kluzo.yaml`, `gates[]`) com as ferramentas da própria stack. O Kluzo não
tem heurística de segurança: ele roda o comando, lê o que o verificador emitiu e devolve os achados ao
implementer. Os campos estão em [config.md](config.md).

## Declaração

| Campo | Regra |
|---|---|
| `run` | o comando do verificador, rodado com `sh` na checkout do nó |
| `format` | `junit` (padrão), `sarif` ou `lines`; só com `run` |
| `report` | arquivo relativo ao worktree; obrigatório com `sarif`, opcional com `lines` (sem ele, lê a saída) |
| `fail_on` | só com `sarif`: `note`, `warning` ou `error` (padrão `error`) |

## Formatos

- **`sarif`**: SARIF 2.1.0. Para cada `runs[].results[]` o nível é o do resultado, senão o do `defaultConfiguration.level`
  da regra, senão `warning` (como a especificação). Resultados abaixo de `fail_on`, e de nível `none`, são ignorados.
  Regra (`ruleId`), arquivo (`locations[0].physicalLocation.artifactLocation.uri`) e linha (`region.startLine`) viram
  uma falha.
- **`lines`**: uma linha `arquivo:linha: mensagem` (ou `arquivo:linha:coluna: mensagem`) por achado. Toda linha que casa reprova.

## Resultado

- Há achado a reprovar: o gate fica `failed`, mesmo com exit 0. Exit diferente de zero também reprova.
- Nenhum achado e exit 0: `passed`.
- `sarif` sem relatório (ausente, fora do worktree ou que não é SARIF): `error`; um verificador que não deixou
  relatório não disse que passou.
- Os achados vão em `GateResult.Failures` (`Test` = regra, `File`, `Line`, `Message` = `nível: texto`), no mesmo
  caminho das falhas de `go test`, e entram no prompt do implementer na seção de gates com arquivo e linha.
  Uma cópia redigida do relatório fica ao lado do log em `logs/gates/` (`.sarif` ou `.txt`).

## Gate `deps` (govulncheck)

Vulnerabilidade em dependência é um gate como os outros, sem código próprio: o `govulncheck` emite SARIF e o
contrato `sarif` decide.

```yaml
gates:
  - name: deps
    run: govulncheck -format sarif ./... > reports/deps.sarif
    report: reports/deps.sarif
    format: sarif
    fail_on: error          # padrão
```

O `govulncheck -format sarif` sai com 0 e marca com `error` só a vulnerabilidade **alcançável** (o código chama
a função vulnerável); a do módulo que o código requer mas não chama vem como `note` (ou `warning`, quando só o
pacote é importado). Com `fail_on: error` só a primeira reprova, com a regra (`GO-AAAA-NNNN`), o arquivo e a
linha do achado voltando ao implementer. `reports/` precisa existir no worktree (o `run` pode criar com
`mkdir -p reports &&`). Sem o relatório, o gate dá `error`. O CI continua rodando `make vuln`.

## Gate `secrets` (gitleaks)

Segredo commitado pelo nó para no gate, antes do push. Como o `deps`, não tem código próprio: o `gitleaks` emite
SARIF e o contrato `sarif` decide. O gate varre só o diff do nó, não o histórico inteiro: o Kluzo põe no ambiente
de todo gate `KLUZO_BASE_SHA`, o commit de onde a tentativa partiu, e o worktree do gate tem esse commit.

```yaml
gates:
  - name: secrets
    run: mkdir -p reports && gitleaks git --redact --no-banner --exit-code 0 --log-opts="$KLUZO_BASE_SHA..HEAD" --report-format sarif --report-path reports/secrets.sarif
    report: reports/secrets.sarif
    format: sarif
```

O `gitleaks` marca todo achado como `error`, então qualquer um reprova, com a regra (`aws-access-token`), o
arquivo e a linha voltando ao implementer. `--redact` é obrigatório: sem ele o relatório traz o valor em
`region.snippet`. O Kluzo lê só `ruleId`, `message.text` (`<regra> has detected secret for file <arquivo>.`),
arquivo e linha, e a cópia do relatório em `logs/gates/` passa pelo redator; o valor do segredo não volta ao
implementer nem vai ao log. Um segredo que já estava na base não é do nó e não reprova.

No `kluzo report`, a seção `gates` mostra por gate as rodadas, quantas passaram, quantas reprovaram e quantos
achados (`findings`, do `gate.finished`) elas trouxeram.

## Testes

`internal/gates/findings_test.go` usa um verificador falso (um script que escreve SARIF e sai com 0):
`TestSARIFGate`, `TestSARIFGatePassesBelowThreshold`, `TestSARIFGateWithoutAReportIsAnError`, `TestLinesGate`, e `TestDepsGateFailsOnlyOnAReachableVulnerability`
(saída gravada do govulncheck com um achado alcançável e outro não) e `TestSecretsGateScansOnlyTheDiffOfTheNode`
(repositório real, um `gitleaks` falso e um segredo falso commitado pelo nó). O relatório está em
`internal/app/report_test.go:TestReportGateFindings`.
A validação da declaração está em `internal/config/config_test.go` (`cfg-bad-gate-format`).
