# F13 · Fila de merge

- **Grupo:** D. Downstream
- **Status:** em andamento

- **O quê:** a integração serial na branch da milestone.
- **Comportamento:**
  - Para cada nó: rebase, freshness gate e merge, depois destrava os dependentes.
  - Hotfix da `main` é sincronizado antes de cada integração, nunca no meio de uma: merge commit `sync main <sha7>` na milestone e os gates da milestone, antes de seguir com o nó. Conflito ou gate vermelho pausa o workspace sem tocar a milestone. As sincronias aparecem no `kluzo report` e no PR da milestone.
  - Conflito de rebase volta para o implementer.
- **Telas:** Workspace › Fila de merge (ordem, nó atual, histórico).
- **Aceite:** se a branch da milestone mudar depois da review, os gates rodam de novo antes do merge.
- **Versão:** v0.2 (na v0.1, merge direto após os gates, porque a execução é sequencial).
