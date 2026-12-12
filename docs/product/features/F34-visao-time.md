# F34 · Visão Time (grafo por papel)

- **Grupo:** E. Visualização do progresso
- **Status:** planejada

- **O quê:** o time do workspace como grafo num canvas, com duas camadas: **Papéis** (cada coluna é um papel e cada card é uma atividade, isto é, um nó de trabalho, na coluna do papel onde ele está agora) e **Modelos** (cada card é um membro do time por modelo, ligado por arestas de delegação). Complementa a [Visão Grafo](F17-visao-grafo.md), que mostra os nós de trabalho, e a lista de [Times em execução](F20-times-em-execucao.md): a mesma informação da F20, vista como fluxo.
- **Comportamento:**
  - **Canvas:** fundo em grade, zoom (+, −, porcentagem), tela cheia, pan e legenda de estados embaixo. Um seletor escolhe o flow (`upstream`, `node`, `closing`) e a camada.
  - **Camada Papéis:** as colunas são os papéis dos flows em `.kluzo/flows` (como na [F05](F05-times-por-flow.md)), sem cadastro separado. Cada card mostra `#issue`, título, `papel · harness · modelo` efetivo (o que o roteador escolheu, com destaque para OpenCode e OpenRouter), progresso de rodadas, custo e o estado em cor: rodando, na fila, bloqueado, review, integrado.
  - **Arestas reais** ligam os cards: linha cheia é "avançou" (foi para o próximo papel) e, em laranja tracejado, "rejeitado ↺" é "retrocedeu" (`on_reject`, por exemplo o `reviewer` devolveu ao `implementer`), com `max_rounds` e rodadas usadas. Gates e fila de merge aparecem como rótulo da aresta (`revisar`, `merge`).
  - O card bloqueado mostra "precisa de você" e leva à escalação (F16). Tocar num card abre o nó (F19); tocar no nome da coluna abre um painel inferior com as atividades do papel, ordenadas por atenção (bloqueado, retrocedeu, rodando, na fila, avançou).
  - **Camada Modelos:** cada membro por modelo é um card, com indicadores ao vivo: o **advisor** (Opus) com chamadas, tokens lidos e o último conselho; a **sessão principal** (Sonnet) com o que edita e testa; a **camada de fork** (roteador, por exemplo o Jev) com o total de forks e cada decisão (qual arquivo, qual ferramenta, retry ou stop) com confiança e marca `sharp` ou `split`; e os **subagentes** (Haiku) que recebem a delegação. Arestas de delegação: aconselha, forks, delegar, e `split ↺` de volta para a sessão principal.
  - Atualiza em até 2 segundos, sem recarregar, como a F17.
- **Telas:** Workspace › Times › Grafo (alternância Lista | Grafo; a lista é a da F20); dentro do grafo, Papéis | Modelos.
- **Aceite:**
  - Os papéis e as arestas vêm só dos flows; mudar um flow muda o grafo sem outra configuração.
  - Cada atividade mostra exatamente um estado, derivado do journal (F28), e a aresta tracejada de retorno só existe quando houve `on_reject`.
  - Na camada Modelos, os números do advisor e do fork (chamadas, tokens, confiança) vêm da telemetria de custo e do roteador (v0.2-h).
  - Todo nó de trabalho ativo aparece em exatamente um papel, igual à F20, e a soma das contagens do grafo bate com a da lista.
  - O harness e o modelo mostrados são os efetivos do nó (o que o roteador escolheu), não só o configurado no papel.
  - Funciona em 390, 768 e 1280 px, sem rolagem horizontal da página.
- **Versão:** v0.4 (depende de F05, F17 e F20, da v0.3; o `harness · modelo` por nó depende do roteador e do OpenCode da v0.2-h e v0.2-i).
