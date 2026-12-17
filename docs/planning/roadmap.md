# Roadmap

A sequência de entregas do Kluzo. Este arquivo é o **único lugar** onde a ordem das entregas é definida:
- o detalhe de cada entrega fica em [`milestones/`](milestones/);
- o comportamento de cada feature fica em [`features/`](../product/features/).

| Entrega | Objetivo | Marco que destrava | Status |
|---|---|---|---|
| [v0.1 · Núcleo](milestones/v0.1.md) | Executar uma milestone do GitHub de ponta a ponta, em sequência, com Claude Code, pela CLI. | **O Kluzo passa a orquestrar o próprio desenvolvimento**: a v0.2 já é executada por ele. | entregue em 03/12/2026: tag `v0.1.0` no merge commit `a537966` |
| [v0.2 · Paralelo e GitLab](milestones/v0.2.md) | Paralelismo seguro, fila de merge, triagem, MCP, OpenCode e GitLab. | Uso real nos projetos em GitLab (Agiclin, Payment.hub). | em andamento: fatias `v0.2-a` (04/12/2026, tag `v0.2.0-a`, merge commit `3549b24`), `v0.2-b` (04/12/2026, tag `v0.2.0-b`, merge commit `81f973f`) `v0.2-c` (05/12/2026, observabilidade das rodadas, tag `v0.2.0-c`, merge commit `118e79b`) , `v0.2-d` (06/12/2026, autonomia do run, tag `v0.2.0-d`, merge commit `673746a`) e `v0.2-e` (06/12/2026, scheduler paralelo, tag `v0.2.0-e`, merge commit `793e1b5`) entregues; `v0.2-f` (guarda e operação) é a próxima |
| [v0.3 · Web e upstream](milestones/v0.3.md) | Web responsiva mobile-first, operada pela tailnet; upstream completo com entrevistas e aprovação do plano. | Operar tudo pelo celular; o humano atua só no upstream. | planejada |
| [v0.4 · Fechamento](milestones/v0.4.md) | Fechamento com relatório, perfis, esteira de workspaces e telas complementares. | Ciclo completo sem CLI: da demanda ao merge na `main`. | planejada |

## Features por entrega

Uma feature pode ser entregue em partes; a tabela mostra o que entra em cada versão.

| Feature | v0.1 | v0.2 | v0.3 | v0.4 |
|---|---|---|---|---|
| F01 Projetos | um projeto, via CLI | | web | |
| F02 Workspaces | um por vez, via CLI | | web | esteira (vários em paralelo) |
| F03 Inbox | | | ● | |
| F04 Configuração `.kluzo/` | ● | | | tela de config |
| F05 Times por flow | | | ● | |
| F06 Perfis | | | | ● |
| F07 Entrevistas | | | ● | |
| F08 Planejamento e crítica | | | ● | tela de rodadas |
| F09 Aprovação do plano | plano manual, aprovado via CLI | | ● | |
| F10 Grafo e scheduler | bloqueio, sequencial | paralelo, contrato, conflito | | |
| F11 Execução de nó | ● | | | |
| F12 Gates | ● | | | aba no nó |
| F13 Fila de merge | merge direto após gates | ● | | |
| F14 Triagem e orçamento | | ● | | aba no nó |
| F15 Propostas de lacuna | | via CLI e tracker | web | |
| F16 Escalações e decisões | | via CLI e tracker | web | |
| F17 Visão Grafo | | | ● | |
| F18 Visão Kanban | | | ● | |
| F19 Execução ao vivo | | | ● | diff |
| F20 Times em execução | | | ● | |
| F21 Custos e métricas | registro | | ● | |
| F22 Fechamento | PR milestone→main sem relatório | fecha as issues e a milestone, apaga a branch da milestone | | ● |
| F23 Tracker | GitHub | GitLab | | |
| F24 Runtimes | Claude Code | OpenCode | | |
| F25 MCP do Kluzo | só `kluzo_result` | completo | | |
| F26 Acesso e permissões | | | ● | tela de ajustes |
| F27 Notificações | | | ● | tela de ajustes |
| F28 Journal e retomada | ● | | | |
| F29 CLI | ● | | | `doctor` na web |
| F30 Visão Estrutura | | | ● | |
| F31 Mapa de código | | `kluzo_changes` | `CodeMapper` + 1 adaptador | |
| F32 Memória do projeto | | | | ● |
| F33 Contexto adicional | | referências e contexto externo | | multi-repo: candidata pós-v0.4 |
| F34 Visão Time (grafo por papel) | | | | ● |

## Por que o GitHub vem antes do GitLab

O repositório do Kluzo está no GitHub. Com o adaptador do GitHub na v0.1, o próprio Kluzo orquestra o seu desenvolvimento a partir da v0.2. É o teste mais honesto da ferramenta. A API de dependências do GitHub (`blocked_by`) é nativa e não exige plano pago; no GitLab Free, as dependências vão na descrição da issue.

## Como as milestones viram issues

Cada item em `milestones/vX.md` tem título, features, área, dependências e critérios de aceite. Na v0.1, cada item foi implementado direto, sem issue. A partir da v0.2, os itens são do tamanho de uma funcionalidade: cada um é fatiado em issues do tamanho de um nó, a lista é aprovada pelo humano, e as issues entram em fatias (milestones no GitHub `v0.2-a`, `v0.2-b`…) que o Kluzo executa. A regra de tamanho das fatias está em [v0.2](milestones/v0.2.md).
