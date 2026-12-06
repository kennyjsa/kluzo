# 0030. Teste removido ou desativado é julgado no review, não por proposta humana

- Status: proposto, implementação adiada. Gatilho: primeira proposta por `test_removed` ou `test_disabled`, fora de `protected_paths`, aprovada pelo Kenny com o 0027 e a AST no binário. Número provisório (0028 e 0029 reservados). Os status do 0020 e do 0027 só mudam no aceite.
- Data: 2026-12-06
- Origem: proposta pp_01M9420RJDF795XEWWSBPZZS61 da v0.2-d (#31) e decisão do dono em 06/12 ("a proposta vai primeiro ao reviewer; só a dúvida real escala"). **Altera** o segundo subitem do item 2 do [ADR 0020](0020-garantias-fora-do-prompt.md) e a seção 3 do [ADR 0027](0027-o-que-conta-como-remocao-de-teste.md).

## Contexto

Remoção líquida de teste e skip adicionado param o nó em `blocked` (`proposal`) até um humano decidir. Foram três paradas até hoje (#14, #19, #31), todas erro da regra, e todas já têm remédio em código (ADR 0027 e a guarda por AST da v0.2-f, que não depende deste ADR). **Não há caso observado que só este ADR resolva.** Ele existe porque o dono decidiu que a mudança legítima e o falso positivo claro não devem esperar humano (ADR 0004).

O review normal roda depois da conferência da guarda e dos gates rápidos, com a mesma issue e o mesmo diff, e o papel `reviewer` já trata "a test removed or weakened" como `blocking`. Uma sessão de triagem separada repetiria esse review e não cabe no contrato (um papel tem um único `output`).

## Decisão

1. **Sem sessão, papel ou proposta novos.** Quando todas as violações da rodada que hoje viram proposta são teste removido ou teste desativado, fora de `protected_paths`, o nó não bloqueia: os itens seguem para o review normal. Qualquer caminho que outra regra mande ao humano (`protected_paths` hoje) continua indo direto ao humano, com a rodada inteira, como hoje.
2. **O reviewer relata, o Kluzo decide em código** (ADR 0023, item 3). A tarefa do review ganha a lista `Tests removed` (ids `T1..n`, caminho, linha, regra, trecho), dentro do envelope de dado não confiável. O `review-result` ganha o campo opcional `tests_removed` (`[{id, answer, criterion, evidence, note}]`), ausente quando a lista é vazia, que cobre exatamente esses ids, cada um com uma resposta:
   - `not_a_removal`: nenhum teste foi removido nem desativado; exige evidência `caminho:linha`;
   - `required`: a remoção é pedida por um critério do plano aprovado; exige o id `ACn` e evidência;
   - `restore`: não se justifica;
   - `unsure`.

   A instrução do reviewer, fora do envelope, diz que todo teste listado passava na base e que `required` só vale quando o critério elimina o comportamento que o teste cobria.
3. **Regra de derivação:**
   - todos `not_a_removal` ou `required`, com `ACn` existente no nó e evidência `caminho:linha` de arquivo que existe no head (mesma conferência dos critérios): os itens são aceitos e o veredito segue as regras de sempre;
   - algum `restore`: finding automático `blocking` por item, e o nó volta ao implementer, como a recusa de proposta faz hoje. O finding é a mensagem ao implementer; enquanto a remoção estiver no diff, o item volta na lista da rodada seguinte;
   - algum `unsure`, sem `restore`: o veredito é derivado primeiro. Se for `approve`, nasce a proposta `change` de hoje, com o motivo do reviewer (cortado e com redact); aprovada, o nó segue para os gates; recusada, volta ao implementer com finding automático por item e conta como uma rodada. Se for `request_changes`, o nó volta ao implementer e os itens voltam na lista seguinte;
   - id sem resposta ou resposta inválida: saída inválida, pelo caminho que já existe. Nada é aceito por omissão.
4. **Limites, só os que já existem.** As rodadas são limitadas por `max_rounds`. Lista maior que o limite de itens da seção `Tests replaced` vai inteira para proposta humana. A lista é recalculada a cada rodada sobre o diff da tentativa, e o reviewer responde todos os itens em toda rodada. Exceção por caminho e hash continua só para proposta aprovada por humano. Não há teto por milestone.
5. **Registro.** Um evento `guard.test_removal`, gravado quando o veredito é derivado: tentativa, rodada, sessão do reviewer e, por item, caminho, linha, regra, resposta, critério, evidência e desfecho. `proposal.decided` continua só de operador humano.
6. **O que o humano vê.** O PR `milestone → main` ganha a seção "Tests removed (accepted by the reviewer)", com os itens aceitos da tentativa integrada de cada nó, em bloco de código, cortada e com redact, como a seção do 0027. A seção usa as respostas do último review da tentativa integrada, guardadas no `Run` do nó. Cada item `required` mostra o texto do critério citado. A proposta por `unsure` aparece em `kluzo proposal list|show`, como qualquer outra.

## Consequências

- O run deixa de parar por remoção legítima ou falso positivo da guarda de teste. Só `unsure`, lista grande demais e caminho protegido chegam ao humano antes do merge.
- **A garantia enfraquece, e mais que no 0027.** Antes: "a contagem de testes não diminui sem humano". Agora: "não diminui sem que o reviewer responda item a item, com registro no journal e no PR; o humano confere no merge da milestone" (ADR 0003). O reviewer continua mitigação, não garantia: pode ser induzido por texto do diff, e o envelope do ADR 0019 só reduz esse risco. Âncoras em código: `required` exige critério do plano que o humano aprovou; `protected_paths` não muda.
- O reviewer roda antes do gate de teste. Ele não sabe se o teste removido ou desativado estava falhando.
- Os testes da própria guarda (`internal/guard/**`) não estão em `protected_paths` e entram nesta regra. Protegê-los é configuração, não conceito novo.
- Não existe revogação de item aceito. O remédio é o PR da milestone.
- Status: 0020 vira `aceito (item 2 alterado pelo 0027 e pelo 0030)`; 0027 vira `aceito (seção 3 alterada pelo 0030)`; `.agents/adr/README.md` ganha a linha do 0030.
- Documentos: `results.md` (campo novo e validação), `prompt.md` e goldens, `roles/reviewer.md` (itens da lista são respondidos no campo, não por finding), `events.md`, `state-machine.md` (linha `proposal` e a transição `in_review → blocked (proposal)`), `security.md`, F22. Sem migração de banco.
- Depende das issues #32 e #33 da v0.2-d integradas. O journal passa a medir quantos itens o reviewer aceita, devolve e escala.

## Alternativas descartadas

- **Sessão de triagem separada, com `approve`/`reject`/`escalate`, teto de 3 e `proposal.decided` por reviewer (rascunho):** repete o review, pede schema ou papel novo, e o teto não tem dado que o sustente.
- **Papel `proposal-triage` com modos `recommend` e `decide`:** em `recommend` o run continua parado, que é o problema; o resto é um subsistema para um caso ainda não observado.
- **Só registrar e deixar o review opinar, sem resposta obrigatória:** o silêncio do reviewer viraria aprovação.
- **Só a AST:** resolve o que foi observado, mas não atende à decisão do dono.
- **Skip continua humano, só remoção passa:** remover um teste que falha engana o gate tanto quanto desativá-lo; a distinção não compra segurança.
