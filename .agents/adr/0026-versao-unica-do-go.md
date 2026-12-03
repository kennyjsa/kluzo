# 0026. Uma versão do Go fixada para build, teste e dist

- Status: aceito
- Data: 2026-12-03

## Contexto

O CI rodava numa matriz com as duas versões do Go suportadas pelo time do Go (1.26 e 1.27), com `check-latest`. Isso trouxe três problemas:
- o binário distribuído não tinha versão definida: a mesma revisão podia sair compilada por patches diferentes, conforme o dia do CI;
- as duas versões discordavam em detalhes de ferramenta (o `gofmt` de uma reformatava o que a outra aceitava), e o código passou a ser escrito para agradar às duas;
- o CI rodava duas vezes por commit, e de novo no PR da branch da milestone, que já tinha rodado no push.

A máquina do desenvolvedor, a sessão do agente e o CI também podiam usar versões diferentes, sem nada que as amarrasse.

## Decisão

1. **Uma versão só.** O `go.mod` declara a versão mínima da linguagem (`go`) e fixa o toolchain exato (`toolchain`, patch incluído). Build, testes, lint, `govulncheck` e `make dist` usam esse toolchain, no CI e localmente (`GOTOOLCHAIN=auto`, o padrão, baixa o toolchain fixado).
2. **O CI lê a versão do `go.mod`.** `actions/setup-go` usa `go-version-file: go.mod`, sem matriz e sem `check-latest`. Não existe outro lugar que repita o número da versão.
3. **Uma vez por commit:** no push de `main` e `milestone/**`, e no PR de qualquer outra branch. O PR de uma branch `milestone/**` não roda de novo, porque o push dela já rodou.
4. **Patch do Go é manutenção de segurança:** o `make vuln` do CI acusa a vulnerabilidade, e o patch novo entra como correção. A troca de versão menor (1.26 → 1.27) é decisão de manutenção registrada em [stack.md](../../docs/architecture/stack.md), feita quando a mais antiga sai de suporte.

## Consequências

- O binário de uma revisão é reproduzível: mesma revisão, mesmo toolchain.
- O código deixa de se adaptar a duas versões de `gofmt` e do vet.
- Metade dos minutos de CI por commit, e nenhum rerun no PR da milestone.
- O CI deixa de avisar sozinho que a próxima versão menor quebrou algo; isso aparece quando a versão é trocada, num commit próprio.
- O Dependabot (`gomod`) atualiza só as dependências do módulo; a diretiva `toolchain` sobe por correção, guiada pelo `make vuln`.
