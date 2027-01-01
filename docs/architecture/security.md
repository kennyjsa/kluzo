# Modelo de segurança

O Kluzo executa agentes de código com permissão para editar arquivos e rodar comandos, e guarda credenciais do tracker. Este documento define o que é protegido, contra o quê, e como. ADR 0018.

## O que proteger

1. **A `main` e o histórico do repositório.**
2. **As credenciais:** o GitHub App ou o token do GitLab, as chaves dos provedores de LLM e os segredos do projeto usados nos gates.
3. **A máquina onde o Kluzo roda:** o notebook ou a VPS do usuário.
4. **O controle do Kluzo:** quem aprova planos, responde escalações e opera os workspaces.

## Ameaças consideradas

| Ameaça | Exemplo |
|---|---|
| Agente faz algo destrutivo por engano | `rm -rf` fora do worktree, `git push --force` |
| Injeção de prompt via conteúdo do repositório ou da issue | Um texto numa issue manda o agente exfiltrar segredos ou aprovar o próprio trabalho |
| Agente tenta pular os portões | Declara gate verde, faz merge sozinho, aplica `plan/approved` |
| Vazamento de segredo em log ou comentário | O token aparece no stream e vai para o journal ou para o tracker |
| Acesso indevido à web | Alguém na rede executa ações |

## Controles

### Portões que agentes não alcançam

- **Merge na `main`:** a credencial do bot não tem permissão de escrita na `main`. A proteção de branch fica do lado do tracker, e o Kluzo só abre o PR.
- **Merge na branch da milestone:** só a fila de merge, executada pelo supervisor, faz. Nenhum papel tem uma ferramenta para isso.
- **Aprovações:**
  - `plan/approved` e os comandos `/kluzo` só valem quando vêm de usuários listados em `tracker.operators`.
  - Labels de dono errado são ignoradas e revertidas.
- **Gates:**
  - O resultado vem do comando ou do CI, nunca do agente.
  - A definição dos gates e os arquivos de configuração que eles usam são lidos da ponta da branch da milestone no despacho do nó, nunca do worktree (ADR 0020).
- **Caminhos protegidos:** um diff que altera `protected_paths` (`.kluzo/**`, configuração de lint e de CI), apaga ou desativa testes vira proposta para o humano, e o nó não entra na fila. Um teste **com nome** movido para outro arquivo de teste do mesmo diff, com a mesma linha e a mesma forma (`go-test`, `go-bench`, `js-case`…), não é remoção, e vale o mesmo para um arquivo de teste apagado cujas declarações reconhecidas têm todas par (ADR 0027, caso 1); `@Test` e `#[test]` só compensam no mesmo arquivo. **Limite conhecido:** o guard não sabe se o runner alcança o arquivo de destino (um arquivo sob `testdata/` ou um existente com restrição de build passa); o reviewer e o merge humano conferem esse resíduo. Um teste **substituído** num arquivo de teste mantido (renomeado ou reescrito) também não bloqueia: por arquivo e por forma, descontadas as movidas, com R declarações removidas e A adicionadas, `A ≥ R` é substituição e `A < R` manda todas as R para proposta, sem substituição parcial (ADR 0027, caso 2). A conferência roda sobre o diff da tentativa; a lista de substituições segue na `SessionDone`, fica no `Run` do nó e vai para o journal como `guard.test_replaced` (linhas cortadas em 300 caracteres e com redact), mesmo quando a mesma rodada vira proposta por outro motivo. Uma supressão de lint nova vira finding `blocking` (ADR 0020).

- **`guard.tests`:** a chave opcional `guard.tests` (`on` por padrão, `off`) liga ou desliga só a guarda de teste removido ou desativado: com `off`, teste apagado, declaração removida e teste desativado não viram proposta, e os pareamentos de testes movidos e substituídos não rodam. As regras de supressão de lint e de caminho protegido continuam ativas. Como `protected_paths`, a chave é lida da base congelada, então o agente não a desliga na própria tentativa. Quem usa `off` assume que o reviewer e o merge humano conferem a perda de testes (ADR 0031; contrato em [config.md](../contracts/config.md)).

### Isolamento do agente

- Cada sessão roda **no worktree do nó**, com o diretório de trabalho fixado nele.
- As ferramentas do harness são limitadas pelo campo `tools` do papel. O `reviewer` é **somente leitura**: sem `edit` e sem `bash`. Ele recebe o resultado dos gates como dado, e assim nunca executa código não confiável.
- **Sem credencial de push:** a sessão do agente não recebe o token do bot. Commit e push são feitos pelo Kluzo, depois de a sessão terminar.
- **Ambiente mínimo:** a sessão recebe só as variáveis do projeto declaradas em `kluzo.yaml` (`runtimes.<name>.env_allow`; o `worktree.setup` recebe as de `worktree.env_allow`). Nenhum `env_allow` aceita `HOME`, `PATH`, `SSH_AUTH_SOCK`, `GIT_*`, `KLUZO_*`, as credenciais do harness nem as variáveis das credenciais do próprio Kluzo, nunca o ambiente completo do Kluzo.
- O kill do grupo de processos acontece em timeout ou cancelamento.
- **Sessão do Claude Code (ADR 0024):** modo `--restricted`, `HOME` sintético por workspace, sem agente SSH, configuração em arquivos `0600` fora do worktree, hook `PreToolUse` para o Kluzo com canário, e git do Kluzo sem hooks nem configuração global. Refs e `.git/config` são conferidos depois de cada sessão.
- **Git do Kluzo e o worktree do nó (ADR 0024, item 4):**
  - **Ordem de restauração.** A configuração do repositório continua sendo lida pelo git do Kluzo, e chaves como `filter.*.smudge`, `diff.external` e `core.sshCommand` executam comandos. A proteção depende de uma ordem: a conferência pós-sessão restaura `.git/config`, `.git/hooks` e os refs antes de qualquer outro git do Kluzo, e o Kluzo nunca roda git com o worktree do nó como diretório enquanto uma sessão pode escrever nele. O snapshot guarda o diretório git do checkout principal e recusa um worktree; a conferência não o resolve de novo.
  - **Escrita e sessões simultâneas (ADR 0028, D3, D4, D6).** O estado de referência (refs, `HEAD`, config e hooks) é tirado com zero sessões em voo e compartilhado pelas sessões que se sobrepõem; quem começa com outra em voo não fotografa de novo. No `Check`, são permitidos os refs que o Kluzo escreve no workspace: a branch de qualquer nó, a da milestone e `refs/kluzo/*`, com a lista calculada no `Check`. O resto (outras branches, `main`, tags, remotos, `HEAD`, config, hooks) é conferido e restaurado, e a adulteração detectada falha todas as sessões em voo naquele momento. Um mutex do processo cobre as operações do Kluzo que escrevem refs, e o `Check` também o toma; o git roda com `gc.auto=0`. Nenhuma operação do Kluzo durante uma sessão escreve em `.git/config` nem em hooks.
  - **Enfraquecimento declarado do item 4 do ADR 0024.** Uma sessão que mova a branch de outro nó ou a da milestone não é pega por esta conferência. O que segura: o merge e os gates usam os SHAs gravados no run, e o merge troca o ref com valor esperado.
  - **Git com token.** `push`, `fetch` e `ls-remote` não leem a configuração do repositório compartilhado (um `url.*.insteadOf` num `.git/config` adulterado desviaria o push): rodam num diretório git próprio do Kluzo, fora de qualquer worktree, com `GIT_OBJECT_DIRECTORY` do repositório; o `ls-remote` roda fora de qualquer repositório. O push envia os commits que os refspecs nomeiam, resolvidos no repositório, e os refs buscados são copiados para `refs/kluzo/fetched/*` com `update-ref`, sob o mutex.
  - **Branch do nó reaproveitada.** `AddWorktree` aceita uma branch do nó que já existe (para o outbox repetir sem dano), então uma tentativa nova apaga a branch antes de criar o worktree; senão ela começaria dos commits da tentativa anterior.
  - **Git LFS.** Sem configuração global, o filtro do LFS não existe para o git do Kluzo: worktrees de repositórios com LFS recebem os ponteiros, não os arquivos. Limite conhecido até alguém pedir.
- **Limite conhecido:** além do controle de credenciais acima, sem sandbox de sistema operacional, o agente roda com o usuário do Kluzo e consegue ler arquivos fora do worktree. A recomendação é rodar o Kluzo com um usuário dedicado, ou num container ou VM. Um sandbox nativo (container por sessão) é candidato a uma versão futura.

### Injeção de prompt

- **Envelope único:** tudo o que vem de fora do Kluzo chega ao agente num envelope de dado não confiável, delimitado por nonce e saneado, tanto no prompt quanto nas respostas MCP ([contracts/prompt.md](../contracts/prompt.md#envelope-de-dado-não-confiável)). Isso inclui issues, comentários, findings, logs, diff e arquivos citados. O saneamento remove caracteres de controle, bidi, zero-width e o bloco Unicode Tags.
- **O próprio diff é não confiável para o reviewer:** ele pode carregar texto plantado via issue ("mudança pré-aprovada"). Por isso o reviewer só lê, e as garantias críticas são aplicadas em código, não pelo julgamento do reviewer.
- **Nenhuma ação privilegiada depende do texto do agente:** aprovar, fazer merge, criar issue e mudar orçamento são operações do supervisor ou do humano.
- `kluzo_propose_node` e `kluzo_ask` só **pedem**. A decisão é sempre humana.

### Gates e credenciais do host

- **Os gates rodam numa checkout limpa do commit do nó**, nunca no worktree em que o agente trabalhou: arquivos ignorados, flags do índice e o `HOME` e os caches de build das sessões não chegam a eles. Sem sandbox de sistema operacional, o agente ainda alcança esses diretórios com o usuário do Kluzo (limite conhecido acima).
- **Os gates rodam código escrito pelo agente**, por isso não recebem segredos por padrão. Só recebem as variáveis em `gates[].env_allow`. A recomendação é rodar os gates em container com egress restrito.
- **Credenciais do host:** se `gh` autenticado, credential helper do git ou chaves em `~/.ssh` estiverem visíveis para o usuário que roda os agentes, o Kluzo recusa iniciar sessões, a menos que `security.allow_host_credentials: true` esteja explícito (ADR 0020).
- **Credencial do modelo:** a sessão só recebe a credencial que o Kluzo passa (`CLAUDE_CODE_OAUTH_TOKEN` ou `ANTHROPIC_API_KEY` no ambiente do Kluzo, ADR 0024). Um `claude` que se diz logado sem essa variável (login no Keychain do macOS, login gerenciado pelo ambiente) é credencial do host: o `doctor` testa o login com o ambiente sintético e **sem** a variável; se ainda houver login, é recusa, como as demais credenciais do host (aviso com `security.allow_host_credentials: true`). O supervisor repete o teste antes de cada sessão. Sem nenhuma das duas variáveis, o `doctor` fica vermelho (saída 3). O HOME sintético não esconde o Keychain do macOS: no Mac, a separação real é um usuário do sistema dedicado ao Kluzo.
- **Exceção do sandbox:** no `kluzo-sandbox`, e só nele, o ensaio pode usar `security.allow_host_credentials: true` e um token pessoal. No TAW e no próprio Kluzo, o operador roda com usuário dedicado e com o GitHub App, para separar o bot do humano no tracker.

### Segredos

- As credenciais do Kluzo vêm de variáveis de ambiente ou de arquivo com permissão `0600`. Nunca do `.kluzo/`, que é versionado.
- O `platform/redact` remove valores de segredos conhecidos e padrões de token de tudo o que vai para o journal, os logs, a web e o tracker.
- O stream bruto das sessões (`logs/sessions/`) também passa pelo redact antes de ser gravado.

### Acesso à web e ao MCP

- **Web:** só pela tailnet (`tsnet`), com identidade por `WhoIs` e os papéis `admin`, `operador` e `leitor`. O modo `--listen` local é só para desenvolvimento e escuta em `127.0.0.1`.
- **MCP:** escuta em `127.0.0.1`, com um token por sessão, revogado quando a sessão termina.

## Responsabilidades do usuário

- Configurar a proteção da `main` no tracker, com merge apenas por humanos.
- Dar à credencial do bot o mínimo necessário: issues, branches `milestone/*` e `issue/*`, PRs, checks.
- Rodar o Kluzo com um usuário dedicado, ou isolado em container ou VM, quando o repositório for sensível.
