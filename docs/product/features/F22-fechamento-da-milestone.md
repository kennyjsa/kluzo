# F22 · Fechamento da milestone

- **Grupo:** F. Fechamento
- **Status:** em andamento

- **O quê:** o gate E2E, o relatório e o MR para a `main`.
- **Comportamento:**
  - Com todos os nós integrados: roda o E2E, depois o `reporter` gera o relatório (entregas, decisões, lacunas, custo, plano × entrega).
  - O Kluzo abre o MR `milestone → main` e avisa você.
  - A descrição do MR lista cada nó integrado como `- Closes #<n> <título> (merge <sha>)`: no seu merge na `main`, o tracker fecha essas issues sozinho. Os nós cancelados ficam em "Not delivered", sem a palavra de fechamento.
  - Quando a tentativa integrada de um nó substituiu testes (ADR 0027), a descrição ganha a seção "Tests replaced": um bloco de código com uma linha por arquivo, `#<issue> <arquivo>: -<removidas> +<adicionadas>`, cortada e com redact. Sem substituições, a seção não aparece.
  - Depois do seu merge, arquiva o workspace e apaga a branch da milestone no remoto (a local fica; num workspace cancelado, a remota também fica). Com o merge humano observado e todos os nós `integrated`, também fecha a milestone do tracker; com algum nó `cancelled` ela fica aberta (detalhe em `docs/contracts/state-machine.md` e `docs/architecture/integrations.md`). O Kluzo não toca na `main` e não cria tag.
- **Telas:** Workspace › Visão geral (estado de fechamento); item na Inbox.
- **Aceite:** o MR só abre com o E2E verde; o relatório vai na descrição do MR.
- **Versão:** v0.4, com o relatório. Na v0.2, fecha as issues e a milestone e apaga a branch da milestone. Na v0.1, só o MR sem relatório: os nós integrados e, na seção "Not delivered", cada nó cancelado com o motivo — quem cancelou e a falha ou o bloqueio anterior).
