# SAD — Prumo Cota: cotação resiliente

**Status:** fatia implementada e validada localmente no Docker Compose. Este SAD descreve o PoC
medido; auditoria imutável, implantação de produção e operação multi-réplica continuam sendo
requisitos/decisões futuras, não capacidades demonstradas.

## 1. Introdução

### Propósito e leitores

Este documento define a fatia de resiliência da Prumo Cota: reduzir o impacto de indisponibilidade
e lentidão das três seguradoras, diminuir consultas repetidas sem misturar corretoras e deixar
explícito para a corretora quando uma resposta estiver degradada. Ele sustenta decisões de produto,
operação, privacidade e custo; não substitui os SLAs ou os contratos das seguradoras.

### Escopo

Incluídos: `POST /quotes`, validação do tenant, fronteira HTTP com as três parceiras, breaker por
parceira, timeout, cache agregado Redis, fallback parcial, telemetria de negócio e execução local
com Compose. A API continua agregando respostas válidas por prêmio crescente.

Fora do PoC: integração com seguradoras reais, autenticação, retry, bulkhead, limitação de chamadas,
paralelização da agregação, armazenamento regulatório de auditoria, persistência do breaker entre
réplicas e mudanças em `cmd/partner-mock/` ou `cmd/loadgen/`. A arquitetura de produção recomenda
auditoria imutável, mas não afirma que este repositório já a implementa.

### Restrições e decisões

| Restrições impostas pelo cenário | Decisões deste SAD |
|---|---|
| Go 1.25, Docker Compose v2, Redis, OpenTelemetry, Jaeger e Prometheus | Cache agregado por cotação, chave com tenant, TTL máximo de 300 s |
| Três mocks instáveis e seus perfis não podem ser alterados | Breaker independente por parceira, timeout de 2 s |
| Cada consulta custa R$ 0,04; cotação comercialmente praticável por até 24 h | Servir apenas cotação completa ainda dentro da validade; não servir stale |
| `X-Tenant-Id` identifica a corretora; CPF e placa são dados pessoais | Fallback parcial identificado no JSON |
| Cotação apresentada é auditável por cinco anos no cenário regulatório | Hospedagem de produção on-premise, sujeita à validação do compliance |

### Pressupostos

| ID | Pressuposto com valor | Origem | Consequência se for falso |
|---|---|---|---|
| P-01 | 30% das cotações repetem o mesmo risco dentro de 300 s; 50% é cenário favorável | Hipótese de planejamento motivada pela recotação repetida descrita no enunciado; não é medição de produção | Se a repetição real for 10%, a economia bruta cai de R$ 95.040 para R$ 31.680/mês; revisar TTL e payback |
| P-02 | Os três campos de resposta e `valid_for_seconds` das parceiras são suficientes para compor uma cotação completa | Contrato atual em `internal/partner/client.go` e exemplos do enunciado | Se a seguradora mudar o contrato, invalidar cache e revisar versão do schema antes de servir a cotação |
| P-03 | A API PoC roda como uma réplica e Redis fica na mesma rede privada da aplicação | `docker-compose.yml` do starter e escopo local do exercício | Com múltiplas réplicas, breakers divergem; o plantonista não pode interpretar uma série como estado global |

## 2. Visão geral da arquitetura

### C4 nível 1 — contexto

```mermaid
flowchart LR
  broker(["Corretora<br/><i>pessoa</i>"])
  platform["Prumo Cota<br/><i>sistema de cotação</i>"]
  insurers(["Seguradoras parceiras<br/><i>sistemas externos</i>"])
  broker -- "solicita cotação e tenant<br/>HTTPS/JSON · X-Tenant-Id" --> platform
  platform -- "solicita preço e risco<br/>HTTPS/JSON" --> insurers
  insurers -- "prêmio, cobertura e validade<br/>HTTPS/JSON" --> platform
  platform -- "cotação, origem e degradação<br/>HTTPS/JSON" --> broker
```

O Prumo intermedeia motores de precificação que não controla; não calcula o prêmio. O retorno da
parceira ou uma cotação válida recuperada do cache é a única origem permitida para `premium_cents`.

### C4 nível 2 — antes

```mermaid
flowchart LR
  broker(["Corretora"])
  api["quotation-api<br/><i>Go · HTTP/JSON</i>"]
  redis[("redis<br/><i>Redis 7 · sem consumidor</i>")]
  collector["otel-collector<br/><i>OTLP → Prometheus/Jaeger</i>"]
  prom["prometheus"]
  jaeger["jaeger"]
  slow["partner-slow"]
  flaky["partner-flaky"]
  degrading["partner-degrading"]
  broker -- "POST /quotes · X-Tenant-Id" --> api
  api -- "HTTP/JSON serial" --> slow
  api -- "HTTP/JSON serial" --> flaky
  api -- "HTTP/JSON serial" --> degrading
  api -- "OTLP traces e métricas HTTP/runtime" --> collector
  collector -- "scrape Prometheus :8889" --> prom
  collector -- "OTLP traces" --> jaeger
  redis -. "sem conexão da API" .- api
```

No código atual a agregação é serial, sem timeout configurado, cache, breaker ou fallback. A API
aborta ao primeiro erro de parceira (`internal/quotation/service.go`).

### C4 nível 2 — depois (PoC implementado)

```mermaid
flowchart LR
  broker(["Corretora"])
  api["quotation-api<br/><i>Go · HTTP/JSON</i>"]
  redis[("redis<br/><i>cache de cotação · TTL</i>")]
  collector["otel-collector"]
  prom["prometheus"]
  jaeger["jaeger"]
  slow["partner-slow"]
  flaky["partner-flaky"]
  degrading["partner-degrading"]
  broker -- "POST /quotes · X-Tenant-Id" --> api
  api -- "lookup/set · chave tenant + risco" --> redis
  api -- "cache miss · HTTP com timeout e breaker próprio" --> slow
  api -- "cache miss · HTTP com timeout e breaker próprio" --> flaky
  api -- "cache miss · HTTP com timeout e breaker próprio" --> degrading
  api -- "OTLP · métricas de cache/breaker e spans" --> collector
  collector -- "scrape :8889" --> prom
  collector -- "OTLP" --> jaeger
```

### Delta

- Acrescenta timeout e breaker individual à fronteira de cada parceira.
- Acrescenta cache Redis da cotação completa, com tenant na chave e validade limitada pelo menor
  TTL configurado e validade devolvida pelas parceiras.
- Altera o serviço de fail-fast para agregar respostas disponíveis e devolver degradação explícita.
- Acrescenta métricas de estado de breaker e resultado de cache; preserva métricas HTTP/runtime.
- Não acrescenta auditoria persistente, paralelismo, retry ou coordenação de estado entre réplicas.

## 3. Requisitos

### Requisitos funcionais

| ID | Requisito verificável |
|---|---|
| RF-01 | A API aceita `POST /quotes` somente com `X-Tenant-Id` conhecido e pedido normalizado; caso contrário responde 400 ou 403 sem chamar parceiras. |
| RF-02 | Em cotação completa, a resposta contém as propostas válidas em ordem crescente de prêmio e nenhum prêmio criado pela plataforma. |
| RF-03 | Um cache hit só pode ocorrer para o mesmo tenant e o mesmo risco normalizado; a resposta informa origem `cache`. |
| RF-04 | Um breaker aberto não inicia requisição à parceira correspondente; o estado meio aberto permite uma única sonda. |
| RF-05 | Quando houver pelo menos uma proposta válida e uma parceira indisponível, a API retorna resposta parcial com `degraded=true` e as parceiras ausentes. |
| RF-06 | Nenhum CPF, placa ou `quote_id` aparece em atributos de span ou rótulos de métricas. |
| RF-07 | Toda cotação apresentada deve ser auditável por cinco anos conforme a premissa regulatória do enunciado; o PoC registra a limitação por não implementar armazenamento imutável. |

### Requisitos não funcionais

O “hoje” abaixo foi medido nesta máquina em `docs/evidencias/antes-reproduce.txt`, com a carga
padrão (10 requisições sequenciais e 200 com 50 em voo). A métrica Prometheus é um histograma
bucketizado e estima quantis; o p95 do relatório loadgen é calculado a partir das amostras e é a
referência comparativa principal. O relatório também mede respostas HTTP 200 e vazão da etapa de
carga. Vazão é o total de requisições concluídas dividido pelo tempo decorrido dessa etapa; não é
uma medição isolada da capacidade de uma parceira nem uma previsão de produção.

| ID | Requisito | Métrica | Hoje | Alvo PoC | Método e origem |
|---|---|---|---:|---:|---|
| RNF-01 | Latência de cotação sob carga padrão | p95 `POST /quotes` | 8,00 s no loadgen; aproximadamente 9,7 s na estimativa Prometheus | ≤ 4,5 s | `make reproduce`; p95 do loadgen e série Prometheus com janela de 1 min; alvo considera até 2 s por parceiro serial e overhead |
| RNF-02 | Proporção de resposta HTTP 200 na carga padrão | respostas 200 / concluídas | 60% | ≥ 99% | relatório loadgen; alvo de verificacao do PoC: tolera no maximo 2 erros em 200 requisicoes, nao representa SLA de producao; resposta parcial so conta como 200 com cotacao valida |
| RNF-03 | Timeout máximo por chamada de parceira | duração da chamada | sem limite configurado | 2 s | `http.Client.Timeout`; decisão baseada no pior caso lento normal de 1,7 s e no teto de 6 s da degradante |
| RNF-04 | Isolamento de cotações | colisões entre tenants | sem cache, portanto não aplicável | 0 colisões | teste de mesmo risco com dois tenants e inspeção da chave Redis |
| RNF-05 | Visibilidade operacional | atraso de série no Prometheus | scrape a cada 5 s; export periódico OTel de 10 s | estado e contadores visíveis em até 20 s | Prometheus scrape + export periódico já configurados; validado durante execução controlada |
| RNF-06 | Privacidade de telemetria | atributos proibidos | não há métricas de negócio no starter | 0 ocorrências de CPF, placa e `quote_id` | revisão dos atributos e teste de instrumentação |
| RNF-07 | Vazão da API sob carga padrão | requisições concluídas por segundo (req/s) | 8,1 req/s | ≥ 8,1 req/s | relatório loadgen em `docs/evidencias/antes-reproduce.txt`: etapa de carga com 200 requisições e 50 em voo, 24,83 s; o alvo é um piso de não regressão medido pela mesma carga, não um SLA de produção |

## 4. Detalhamento da arquitetura

### Decisão D-01 — timeout e circuit breaker

**Contexto.** A parceira `partner-slow` responde normalmente entre 1,3 e 1,7 s; `partner-degrading`
pode chegar a 6 s; `partner-flaky` falha 40% das vezes. Espera ilimitada prende recursos e falhas
isoladas derrubam hoje a resposta inteira.

**Opções.** Um breaker global (mistura falhas independentes), um por tenant e parceira (multiplica
estado sem evidência de necessidade), uma biblioteca ou uma máquina de estados pequena com relógio
injetável.

**Escolha.** Breaker em memória por parceira, implementado como máquina de estados pequena em
`internal/resilience/breaker.go`. Timeout de 2 s no cliente. Três falhas consecutivas
dentro de 10 s abrem o circuito; cooldown de 10 s; no meio aberto somente uma sonda; sucesso da sonda
fecha e falha reabre. Timeout, erro de transporte e status não-2xx contam como falha; cancelamento
do cliente não deve ser contabilizado como indisponibilidade do parceiro.

**Consequências.** A máquina pode ser testada sem `sleep`, usando relógio falso, e estado individual
é visível. O limiar reage à rajada determinística da `partner-flaky` documentada em
`docs/smoke-test-factibilidade.md`. O timeout de 2 s deixa margem de 300 ms sobre o pior caso normal
de `partner-slow`, mas transforma saturação prolongada da degradante em falha. Estado em memória
não coordena réplicas. A escolha de três falhas em sequência pode oscilar com a taxa de falha de
40%; cooldown e sonda única limitam a frequência de chamadas, mas não eliminam essa consequência.

### Decisão D-02 — cache

**Contexto.** Cada cotação completa consulta três parceiras a R$ 0,04 por consulta. A resposta só é
comercialmente praticável por até 24 h; o mock informa validade padrão de 300 s.

**Opções.** Cache por parceira (retém respostas parciais e exige composição/versionamento) ou cache
agregado (uma leitura devolve as três cotações); TTL comercial até 24 h ou TTL limitado pela
validade efetiva do prêmio.

**Escolha.** Cache agregado em Redis, TTL configurável com default de 300 s, reduzido se qualquer
`valid_for_seconds` da resposta for menor. Cacheia somente agregação completa e válida. A chave
literal é:

```text
quote:v1:{tenant_id}:{hex(HMAC-SHA-256(CACHE_KEY_SECRET, JSON_CANONICO_DO_PEDIDO_NORMALIZADO))}
```

`tenant_id` vem de `X-Tenant-Id`; o JSON canônico inclui documento, ano de nascimento, placa
normalizada, modelo, ano, valor e cobertura. O HMAC impede que CPF/placa fiquem legíveis ou que uma
chave determinística simples facilite enumeração; o valor do cache contém somente a resposta
necessária, sem o pedido original. A chave inclui explicitamente o tenant. Quando o breaker abre,
o serviço ainda consulta primeiro o Redis: uma resposta completa não expirada continua sendo
servida até o TTL e informa `source="cache"` (sem `degraded`, pois é uma cotação completa). Se a
entrada expirou, não é servida stale; o pedido segue às parceiras e o breaker aberto é
curto-circuitado, produzindo resposta parcial ou 502 conforme a D-03. A única invalidação
antecipada é por versão do prefixo da chave (`quote:v1`); não há invalidação por evento no PoC.
Redis remove automaticamente as entradas no TTL, limitado a 300 s e à validade retornada pelas
parceiras. `CACHE_KEY_SECRET` aceita pelo menos 32 bytes; no Compose, se não for fornecido, o
processo gera uma chave efêmera em memória, coerente com o Redis sem persistência. Produção deve
injetar segredo estável via gerenciador de segredos, sem registrá-lo no repositório.

**Consequências.** Uma leitura economiza três consultas somente em hit completo; parcial não é
cacheada. A falha do Redis vira miss operacional: registra erro de cache e segue para parceiros,
sem sucesso fabricado nem indisponibilidade provocada pelo cache. TTL conservador limita risco de
prêmio vencido, mas pode reduzir economia frente ao teto comercial de 24 h. Concorrência de duas
requisições idênticas não é singleflight e pode comprar duplicado.

### Decisão D-03 — fallback

**Contexto.** O serviço atual aborta e perde propostas já recebidas quando qualquer parceira falha.
Prêmio inventado ou proposta vencida não é aceitável.

**Opções.** Proposta parcial, cotação anterior stale ou recusa explícita sempre que houver falha.

**Escolha.** Retornar propostas atuais válidas das parceiras que responderam, com `degraded=true`,
`source="live"` e `unavailable_partners`. Uma resposta completa cacheada usa `source="cache"` e
`degraded=false`. Se nenhuma parceira produzir proposta válida e não houver hit válido, retornar
erro explícito 502. Não servir stale.

**Consequências.** A corretora continua vendo prêmios rastreáveis e sabe qual parceiro falta; a
resposta parcial não representa comparação completa. A resposta JSON muda. Cotação parcial não é
cacheada; toda apresentação continua exigindo trilha de auditoria em produção, ausente no PoC.

### Decisão D-04 — hospedagem

**Contexto.** O pedido contém CPF e placa; o enunciado atribui à corretora o papel de controladora e
à Prumo o de operadora, além de pressupor retenção de cinco anos.

**Opções.** Cloud pública integral, on-premise ou híbrido (dados/registros locais e plano de controle
sem dados pessoais).

**Escolha.** On-premise para o cenário de produção, com aplicação, Redis, observabilidade e
repositório imutável de auditoria dentro da zona aprovada pelo encarregado. O PoC permanece local
em Docker Compose. O local definitivo depende da análise jurídica, dos contratos e da residência
dos dados; não se presume que o Compose seja ambiente de produção.

**Consequências.** Mantém controle de residência e segregação, mas transfere à Prumo CAPEX,
disponibilidade física, atualização e operação. Cloud integral é descartada no desenho-base por
exigir validação explícita de residência, subprocessadores e controles contratuais; não se afirma
que cloud seja juridicamente proibida.

### C4 nível 3 — componentes da fatia (implementados no PoC)

```mermaid
flowchart LR
  handler["quotation.API<br/><i>valida tenant e pedido</i>"]
  service["quotation.Service<br/><i>cache, agregação parcial, ordenação</i>"]
  cache["cache.RedisStore<br/><i>chave tenant + risco, TTL</i>"]
  client["partner.Client<br/><i>timeout HTTP</i>"]
  breaker["resilience.Breaker<br/><i>closed/open/half-open por parceiro</i>"]
  metrics["observability.Metrics<br/><i>cache e estado breaker</i>"]
  redis[("Redis")]
  partners(["partner-slow · partner-flaky<br/>partner-degrading"])
  handler -- "tenant + pedido normalizado" --> service
  service -- "GET/SET cotação completa" --> cache
  cache -- "RESP" --> redis
  service -- "Quote(partner, context)" --> client
  client -- "consultar somente se permitido" --> breaker
  breaker -- "autoriza ou rejeita chamada" --> client
  client -- "HTTP/JSON com timeout" --> partners
  breaker -- "estado/transição" --> metrics
  service -- "hit/miss/erro de cache" --> metrics
  service -- "resposta completa ou degradada" --> handler
```

### Limites conhecidos não resolvidos

| Limite | Gatilho | Efeito para a corretora |
|---|---|---|
| Sem limite de chamadas simultâneas por parceira | Muitas corretoras em miss ao mesmo tempo, especialmente com Redis vazio | Parceira pode saturar; timeout e breaker reduzem duração/chamadas após falhas, mas não limitam concorrência inicial |
| Breaker vive na memória do processo | Duas ou mais réplicas ou reinício da API | Cada réplica aprende a falha separadamente e pode continuar sondando enquanto outra está aberta |
| TTL é a única invalidação de cache | Prêmio muda ou há correção antes dos 300 s | Cotação válida segundo a resposta antiga pode permanecer até expirar; não há invalidação por evento |
| Sem quota por tenant | Uma corretora envia grande volume em concorrência | Pode consumir conexões, CPU e consultas das demais corretoras; autenticação/rate limit estão fora do PoC |

## 5. Implementação e implantação

### Construção da fatia

| Mecanismo | Arquivo | Verificação |
|---|---|---|
| Timeout HTTP e classificação de erro | `internal/partner/client.go` | `httptest.Server` lento/cancelado e assert do erro associado ao parceiro |
| Máquina de estados | `internal/resilience/breaker.go` | relógio falso; abertura, bloqueio sem chamada, sonda meio aberta e recuperação |
| Redis e chave | `internal/cache/redis.go` | testes de chave com tenants distintos e cache fake; integração no Compose |
| Cache e fallback parcial | `internal/quotation/service.go`, `internal/quotation/request.go` | teste de hit, miss, parcial ordenada, ausência total e origem no JSON |
| Métricas/traces | `internal/observability/metrics.go` e fronteira dos componentes | séries no Prometheus e eventos de span de cache hit e curto-circuito no Jaeger |
| Configuração e ligação | `internal/platform/config.go`, `cmd/quotation-api/main.go`, `docker-compose.yml` | configuração inválida falha no boot; ambiente saudável e testes |

O breaker foi implementado como máquina de estados local, expondo os três estados e aceitando
relógio injetável para testes determinísticos sem espera real. O cliente Redis está declarado em
`go.mod`/`go.sum`; Redis é a única dependência nova de runtime. Não foi adicionada biblioteca de
circuit breaker.

O starter já inicializa OTel. Métricas novas usam o `MeterProvider` existente. O estado é exposto
como gauge `quotation_breaker_state` com valor 0=closed, 1=open, 2=half_open e atributo `partner`;
`quotation_breaker_transitions_total` mantém a série temporal de transições com `partner`, `from` e
`to`, evitando perder uma sonda meio aberta mais curta que o intervalo de scrape. O cache emite
`quotation_cache_requests_total` com `result=hit|miss|error`. Latência de parceiro
reutiliza `http_client_request_duration_seconds` e `server_address`; só se a série não permitir
separação confiável será criado histograma de domínio. As três métricas de negócio e a métrica de
latência do cliente foram encontradas no Prometheus. Nenhuma etiqueta terá CPF, placa ou
`quote_id`.

### Onde roda

O PoC roda no Compose existente; API/Redis/Collector/Prometheus/Jaeger compartilham a rede definida
em `docker-compose.yml`. Redis indisponível não impede o processo de iniciar; chamadas seguem como
misses com telemetria. Produção segue o on-premise decidido na D-04, com controles de acesso,
segregação, backup e armazenamento de auditoria ainda a construir.

### Resultados medidos

| Execução | Baseline sequencial | Carga de 200 requisições / 50 em voo |
|---|---|---|
| Antes | 5/10 respostas 200; p95 2,03 s | 120/200 respostas 200 (60%); p95 8,00 s; 8,1 req/s |
| Depois | 10/10 respostas 200; p95 2,04 s | 200/200 respostas 200; p95 3,82 s; máximo 3,87 s; 51,3 req/s |

O p95 da carga do loadgen caiu 52,3% e o alvo PoC de 4,5 s foi atendido. Na execução completa do
loadgen (baseline mais carga, 210 lookups), foram 163 hits e 47 misses: 77,62%. Esse hit rate é
característico dos cinco pedidos repetidos pelo gerador, não uma previsão de produção.

O p95 temporal do Prometheus é `histogram_quantile` de buckets com taxa de 1 min. Para tornar a
série temporal legível, foi feita uma amostra suplementar de 40 riscos distintos, um em voo,
entre 18:39:20 e 18:40:32 UTC. O loadgen calculou p95 de 2,03 s e o Prometheus chegou a
aproximadamente 2,425 s na janela consultada em 18:40:45 UTC. Essa amostra explicita a série
temporal e não substitui o p95 de 3,82 s da carga padrão 200/50; os estimadores, as populações e
as janelas são diferentes. Os gráficos mantêm a mesma consulta e os vetores de escala 0/10 para
ANTES e DEPOIS; o eixo visual do Prometheus vai de 0 a 11 por margem automática.

Na janela Prometheus de 18:35:45 a 18:40:45 UTC da `partner-flaky`, o contador registrou 2
transições closed→open, 8 open→half_open, 7 half_open→open e 1 half_open→closed. A captura
mostra os degraus temporais `open`, `half_open` e `closed`; depois da única sonda bem-sucedida, uma
falha posterior abriu o circuito novamente. O Jaeger também confirmou um cache hit e um
short-circuit sem span HTTP para a parceira isolada.

## 6. Operação e gestão de mudanças

### Sinais e alertas

| Alerta | Expressão/limiar | Ação |
|---|---|---|
| Parceira isolada | `quotation_breaker_state == 1` por mais de 2 min, filtrado por `partner` | Confirmar health/latência da parceira, verificar erros e acionar contato contratado; não forçar fechamento manual |
| Cache degradado | taxa `error / (hit + miss + error)` acima de 1% por 5 min | Verificar conectividade/uso de memória do Redis; manter fail-open e acompanhar custo/latência |
| Hit rate abaixo do pressuposto | `hit / (hit + miss)` abaixo de 20% por 1 h após janela de aquecimento | Validar normalização, TTL e padrão de risco; recalcular TCO antes de alterar TTL |

As consultas finais e suas janelas estão em `docs/evidencias/depois-prometheus-queries.txt`. Os
nomes e rótulos foram confirmados nas séries do Prometheus. Os limiares acima são alvos
operacionais do SAD, não alertas já provisionados no starter.

### Runbook: breaker da `partner-flaky` aberto

1. Confirmar no Prometheus que `quotation_breaker_state` de `partner-flaky` está aberto e
   observar o p95 de saída em `http_client_request_duration_seconds` por `server_address`.
2. Consultar logs da API e `GET /healthz`; distinguir timeout de 2 s de falha de processo/Collector.
3. Confirmar a saúde da parceira e, se necessário, seu endpoint de configuração operacional; não
   aumentar timeout nem fechar o breaker para “testar”.
4. Verificar no trace que a chamada foi curto-circuitada (sem span cliente para essa parceira) e
   que a resposta está degradada com os parceiros ausentes.
5. Aguardar o cooldown e a sonda única; se a sonda falhar repetidamente por 10 min, escalar para o
   plantão de integração e para o contato da seguradora. Não limpar o Redis nem alterar a semente
   dos mocks como ação de produção.
6. Encerrar incidente quando o breaker voltar a fechado, latência se mantiver abaixo do timeout e
   respostas completas forem observadas. Registrar duração e impacto em cotações parciais.

### Mudança de TTL

TTL é política de validade e custo. Alteração exige proposta da operação com hit rate, validade
mínima contratual, custo de consultas e risco de prêmio vencido; aprovação do produto e compliance;
mudança versionada em configuração; implantação gradual; comparação de `hit/miss`, respostas
cacheadas e validade; rollback para 300 s se qualquer proposta ultrapassar sua validade. Nenhuma
mudança pode exceder `valid_for_seconds` nem o teto comercial de 24 h.

## 7. Recuperação de desastres

RPO refere-se à perda máxima de dados; cache pode ter RPO zero por ser descartável. O repositório
atual não implementa auditoria, portanto os RTO/RPO de auditoria abaixo são requisitos da
arquitetura de produção, não capacidades demonstradas pelo PoC.

| Classe | RPO proposto | RTO proposto | Recuperação |
|---|---:|---:|---|
| Cache Redis | 300 s (ou perda total aceitável) | 15 min | Recriar vazio; requests seguem ao parceiro; acompanhar custo e concorrência |
| Estado do breaker | estado pode ser perdido no reinício | 1 min | Reiniciar fechado e reavaliar respostas; primeira rajada pode atingir parceiro |
| API/configuração | 15 min para configuração versionada | 1 h | Restaurar artefato/configuração aprovada e healthcheck |
| Registro imutável de auditoria | ≤ 5 min de replicação | 4 h | Restaurar cópia replicada, verificar integridade e reconciliar intervalo |
| Métricas e traces operacionais | 1 h de retenção deste PoC; sem requisito regulatório | 4 h | Recriar stack; não usar telemetria como livro-razão de auditoria |

### Cenários

**Redis perdido.** A API segue fail-open, mas todas as cotações passam a consultar as parceiras:
R$ 0,12 por cotação, R$ 14.400 por dia útil ou R$ 316.800 por mês, contra R$ 221.760/mês no
pressuposto de 30% de hit. O custo incremental é até R$ 95.040/mês enquanto vazio; a concorrência
simultânea pode empurrar `partner-degrading` ao timeout antes de o custo ser percebido. Recriar
Redis vazio, verificar saúde e observar latência, breakers e aquecimento.

**Uma parceira fora por seis horas.** Com fallback parcial e três parceiras, cada cotação sem hit
consulta as outras duas e marca a ausente. Ao ritmo médio do cenário (15 mil cotações/h), seis
horas representam 90 mil cotações: custo de R$ 7.200 nas duas parceiras restantes (em vez de
R$ 10.800 se as três respondessem), mas a corretora recebe proposta incompleta. Recuperar após
sondas bem-sucedidas e validar completude; não servir preço vencido.

**Perda do site/região.** A corretora recebe indisponibilidade até failover; RTO máximo proposto é
4 h e o RPO de auditoria é até 5 min. O custo de consultas durante indisponibilidade é zero porque
não há cotação apresentada, mas a receita potencial perdida ao ritmo do cenário é até
90 mil × R$ 0,25 = R$ 22.500 em seis horas (assumindo recuperação em seis horas; a perda cresce
linearmente). Recuperar serviço em local aprovado, reconciliar auditoria, validar segregação e
retomar tráfego gradualmente.

## 8. Tecnologias, custos e pessoal

### Consultas a parceiros

Base: 120.000 cotações/dia útil × 22 dias = 2.640.000 cotações/mês; três consultas por cotação;
R$ 0,04/consulta; receita de R$ 0,25 por cotação entregue = R$ 660.000/mês. As linhas de hit rate
são cenários de planejamento, não resultados da carga do loadgen.

| Cenário | Hit rate | Consultas/mês | Custo/mês | Economia vs. zero | Custo/receita |
|---|---:|---:|---:|---:|---:|
| Hoje / sem cache | 0% | 7.920.000 | R$ 316.800 | R$ 0 | 48% |
| TTL 300 s — pressuposto base P-01 | 30% | 5.544.000 | R$ 221.760 | R$ 95.040 | 33,6% |
| TTL 300 s — cenário favorável | 50% | 3.960.000 | R$ 158.400 | R$ 158.400 | 24% |

Fórmulas: `consultas = cotações × 3 × (1 − hit_rate)`; `custo = consultas × R$ 0,04`.
A execução de laboratório mediu 77,62% de hit em 210 lookups, repetindo somente cinco corpos; o
resultado não alimenta esta tabela nem representa tráfego de produção. O hit rate pode superar
98% após aquecimento completo de um conjunto tão pequeno.

### Infraestrutura e auditoria

Estimativas de orçamento para capacidade compartilhada on-premise, não cotações de fornecedor:
Redis 2 GiB reservado R$ 250/mês; Collector/Prometheus/Jaeger e retenção operacional de uma hora
R$ 150/mês incremental; total operacional de base R$ 400/mês. Redis efêmero do PoC custa R$ 0
incremental localmente. Produção requer orçamento de disponibilidade/backup adicional.

Para estimar auditoria, assume-se 2 KiB por cotação apresentada e armazenamento a R$ 0,25/GB-mês,
sem compressão, réplicas ou custo de busca. A unidade é **cotação apresentada**, independentemente
de cache hit:

| Marco | Cotações retidas | Volume estimado | Custo de armazenamento |
|---|---:|---:|---:|
| Ano 1, média do ano | 15,84 milhões | 30,2 GiB médios | R$ 90,60/ano (R$ 7,55/mês médio) |
| Ano 1, fim do ano | 31,68 milhões | 60,4 GiB | R$ 15,10/mês |
| Ano 5, média do ano | 142,56 milhões | 271,8 GiB médios | R$ 815,40/ano (R$ 67,95/mês médio) |
| Ano 5, fim do ano | 158,4 milhões | 301,9 GiB | R$ 75,48/mês |

O preço unitário e os 2 KiB são hipóteses para dimensionamento e devem ser substituídos por medição
de payload e proposta de armazenamento imutável. A cache não reduz a quantidade de auditorias:
cada resposta apresentada, inclusive cache hit ou parcial, precisa de registro.

### Pessoal e veredito

Estimativa de operação: 0,1 FTE de plataforma (16 h/mês × R$ 150/h = R$ 2.400/mês) e 4 h/mês de
compliance/auditoria (R$ 180/h = R$ 720/mês), total de R$ 3.120/mês. Construção inicial de referência:
160 h de engenharia × R$ 150/h = R$ 24.000, custo único; não inclui equipe das seguradoras.

No pressuposto-base de 30% de hit, economia bruta de R$ 95.040/mês menos R$ 400 de infraestrutura
incremental e R$ 3.120 de operação deixa R$ 91.520/mês antes do armazenamento imutável, impostos e
custos de integração. O custo único de construção se recuperaria em aproximadamente 0,26 mês
(R$ 24.000 / R$ 91.520). O veredito é favorável **se** P-01 se confirmar; abaixo do hit rate de
aproximadamente 1,1%, a economia bruta já não cobre os R$ 3.520/mês de infra e pessoal considerados.

## Referências de execução

- Baseline medido: `docs/evidencias/antes-reproduce.txt`.
- Consulta e janela Prometheus do baseline: `docs/evidencias/antes-prometheus-query.txt`.
- Captura Prometheus do baseline: `docs/evidencias/antes-p95-prometheus.png`.
- Carga final medida: `docs/evidencias/depois-reproduce.txt`.
- Consultas, janelas e capturas Prometheus: `docs/evidencias/depois-prometheus-queries.txt` e os três arquivos `depois-*-prometheus.png`.
- Traces Jaeger de cache hit e breaker aberto: `docs/evidencias/depois-jaeger-traces.txt`.
- Testes: `docs/evidencias/go-test.txt`.
- Sequência determinística das parceiras: `docs/smoke-test-factibilidade.md`.
- Contrato de falhas atual: `internal/quotation/handler.go` e `internal/quotation/request.go`.
