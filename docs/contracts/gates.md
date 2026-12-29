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

## Testes

`internal/gates/findings_test.go` usa um verificador falso (um script que escreve SARIF e sai com 0):
`TestSARIFGate`, `TestSARIFGatePassesBelowThreshold`, `TestSARIFGateWithoutAReportIsAnError`, `TestLinesGate`.
A validação da declaração está em `internal/config/config_test.go` (`cfg-bad-gate-format`).
