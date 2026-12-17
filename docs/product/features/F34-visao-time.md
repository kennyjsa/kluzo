# F34 · Visão Time (grafo por papel)

- **Grupo:** E. Visualização do progresso
- **Status:** planejada

- **O quê:** o time do workspace como grafo, em que cada nó é um papel (`business`, `po`, `requirements`, `architect`, `implementer`, `reviewer`, `reporter` etc.) e cada aresta é um handoff: quem entrega para quem. Complementa a [Visão Grafo](F17-visao-grafo.md), que mostra os nós de trabalho, e a lista de [Times em execução](F20-times-em-execucao.md): a mesma informação da F20, vista como fluxo.
- **Comportamento:**
  - Os papéis e as arestas são derivados dos flows em `.kluzo/flows` (como na [F05](F05-times-por-flow.md)): cada passo com `role` é um nó, e a ordem dos passos dá as arestas. Não há cadastro separado.
  - Um seletor escolhe o flow (`upstream`, `node`, `closing`). O mesmo papel em vários flows aparece em cada um, com o total somado no painel.
  - Os passos que não são papel (gates, fila de merge) aparecem como rótulo na aresta onde estão, por exemplo `build, lint` entre `implementer` e `reviewer`.
  - Arestas de retorno (`on_reject`) são tracejadas e mostram o limite de rodadas (`max_rounds`) e quantas já foram usadas. Planner ⇄ critic aparece como um par com seta de ida e volta.
  - Cada papel mostra: o estado agregado (ativo, bloqueado, ocioso, concluído, aguarda), `harness · modelo` (inclui o advisor e o fallback, e destaca quando o roteador mandou nós para outro harness, como OpenCode com modelo do OpenRouter), a contagem de nós de trabalho nele e o custo acumulado.
  - Cada aresta mostra quantos nós de trabalho passaram por ela e quantos estão esperando o próximo papel (fila).
  - Tocar num papel abre um painel inferior (bottom sheet) com as atividades dele, uma por nó de trabalho, cada uma com indicador de estado, harness·modelo, custo e um link para o nó (F19). Os estados são:
    - **rodando:** há uma sessão ativa do papel no nó;
    - **na fila:** o nó chegou ao papel e espera vaga (orçamento, paralelismo ou dependência);
    - **avançou:** o papel terminou e o nó foi para o próximo papel (mostra qual);
    - **retrocedeu:** o nó voltou a este papel por `on_reject` (por exemplo, o `reviewer` devolveu ao `implementer`), com a rodada usada e o motivo;
    - **bloqueado:** espera uma resposta humana (escalação).
  - A lista ordena por atenção: bloqueado, retrocedeu, rodando, na fila e, por último, avançou. Tocar numa aresta abre as atividades que passaram por ela.
  - Atualiza em até 2 segundos, sem recarregar, como a F17.
- **Telas:** Workspace › Times › Grafo (alternância Lista | Grafo; a lista é a da F20).
- **Aceite:**
  - Os papéis e as arestas vêm só dos flows; mudar um flow muda o grafo sem outra configuração.
  - Cada atividade mostra exatamente um dos estados acima, derivado do journal (F28), e `retrocedeu` aparece só quando houve `on_reject`.
  - Todo nó de trabalho ativo aparece em exatamente um papel, igual à F20, e a soma das contagens do grafo bate com a da lista.
  - O harness e o modelo mostrados são os efetivos do nó (o que o roteador escolheu), não só o configurado no papel.
  - Funciona em 390, 768 e 1280 px, sem rolagem horizontal da página.
- **Versão:** v0.4 (depende de F05, F17 e F20, da v0.3; o `harness · modelo` por nó depende do roteador e do OpenCode da v0.2-h e v0.2-i).
