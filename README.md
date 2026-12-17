# Prumo Cota - cotacao resiliente

Implementacao do PoC de circuit breaker, cache Redis, fallback parcial e telemetria descritos em
[docs/sad.md](docs/sad.md). O enunciado original foi preservado em
[docs/enunciado.md](docs/enunciado.md).

## Executar localmente

Requisitos: Go 1.25 e Docker com Compose v2.

```bash
docker compose up -d --build --wait
docker compose ps
docker compose run --rm loadgen
go test ./...
go vet ./...
```

Se `make` estiver instalado, `make up`, `make ps`, `make reproduce`, `make test` e `make vet`
executam os alvos equivalentes. O ambiente local expoe:

| Servico | Endereco |
|---|---|
| API de cotacao | <http://localhost:8080> |
| Prometheus | <http://localhost:9090> |
| Jaeger | <http://localhost:16686> |

`docker compose down -v` remove o ambiente e seus dados efemeros. Prometheus, Jaeger e Redis nao
usam volumes persistentes neste PoC; capture as evidencias antes de derrubar a stack.

## Implementado e proposto

| Implementado no PoC | Proposto para producao, ainda nao implementado |
|---|---|
| Timeout, breaker em memoria por parceira, cache Redis tenant-scoped, fallback parcial e metricas/traces de negocio | Auditoria imutavel retida por cinco anos, coordenacao de breaker entre replicas, autenticacao e limites de concorrencia |

O que foi protegido foi a cotacao contra lentidao/falha das parceiras e contra mistura de corretoras:
timeout de 2 s e breaker por parceira, mais cache agregado Redis com chave tenant-scoped e fallback
parcial rastreavel. Uma cotacao completa sem hit pode comprar ate tres consultas (R$ 0,12); o
pressuposto de 30% de hit no SAD reduz esse custo mensal estimado de R$ 316.800 para R$ 221.760,
antes dos custos de infraestrutura e operacao. O PoC nao implementa o livro-razão imutavel exigido
para producao.

- Timeout de 2 s e breaker independente por parceira: 3 falhas consecutivas dentro de 10 s abrem
  o circuito; cooldown de 10 s e uma unica sonda em `half_open`. Uma chamada com breaker aberto
  nao chega a iniciar HTTP.
- Cache agregado no Redis, TTL padrao maximo de 300 s e reduzido pela menor validade retornada
  pelas parceiras. A chave exata e:

  ```text
  quote:v1:{tenant_id}:{hex(HMAC-SHA-256(CACHE_KEY_SECRET, JSON_CANONICO_DO_PEDIDO_NORMALIZADO))}
  ```

  `tenant_id` vem do cabecalho `X-Tenant-Id`; o HMAC e calculado sobre o pedido normalizado.
  Somente respostas completas sao cacheadas; nao ha stale.
- Se alguma parceira falhar, as propostas validas restantes sao retornadas como
  `source="live"`, `degraded=true` e `unavailable_partners`. Sem proposta valida, a API retorna
  502. Falha do Redis nao impede a consulta as parceiras.
- Metricas e atributos:
  - `quotation_breaker_state{partner}`: 0=closed, 1=open, 2=half_open.
  - `quotation_breaker_transitions_total{partner,from,to}`: transicoes do breaker.
  - `quotation_cache_requests_total{result}`: `result=hit|miss|error`.
  - Latencia HTTP existente `http_client_request_duration_seconds` (histograma Prometheus com
    sufixo `_bucket`), discriminada por `server_address`; foi reutilizada, nao criada pelo PoC.
  - Eventos de trace: `quote.cache.hit` e `partner.breaker.short_circuit` (atributo `partner`).
    CPF, placa e `quote_id` nao sao atributos de span nem labels de metrica.

Quando o breaker abre, o servico ainda consulta primeiro o Redis: uma cotacao completa nao expirada
e servida ate seu TTL, com `source="cache"`; quando expira, nao e servida stale e a chamada a
parceira aberta e curto-circuitada.

## Resultados medidos

| Execucao | Baseline sequencial | Carga (200 requisicoes, 50 em voo) |
|---|---|---|
| Antes | 5/10 respostas 200; p95 2,03 s | 120/200 (60%); p95 8,00 s; 8,1 req/s |
| Depois | 10/10 respostas 200; p95 2,04 s | 200/200; p95 3,82 s; maximo 3,87 s; 51,3 req/s |

O p95 medido pelo loadgen caiu 52,3%. A execucao DEPOIS completa (baseline e carga, 210
lookups) teve 163 hits e 47 misses, ou 77,62%. Esse numero reflete o gerador repetindo cinco
pedidos; nao e uma previsao de producao. O histograma Prometheus e o p95 do loadgen usam janelas
e estimadores diferentes; os graficos sao evidencias temporais e mantem a mesma escala antes e
depois, nao substituem o relatorio do loadgen.

Para tornar legivel a serie temporal DEPOIS, foi feita uma amostra suplementar de 40 riscos
distintos, um em voo, entre 18:39:20 e 18:40:32 UTC. O loadgen mediu p95 de 2,03 s nessa amostra;
o histograma Prometheus chegou a aproximadamente 2,425 s na janela de 1 min consultada em
18:40:45 UTC. Essa amostra explica o grafico, mas nao substitui a comparacao padrao 200/50 acima.

## Evidencias

- Relatorios medidos: [ANTES](docs/evidencias/antes-reproduce.txt) e
  [DEPOIS](docs/evidencias/depois-reproduce.txt).
- Amostra temporal suplementar DEPOIS: [relatorio](docs/evidencias/depois-timeseries-load.txt).
- Prometheus ANTES: [p95](docs/evidencias/antes-p95-prometheus.png) e
  [consulta/janela](docs/evidencias/antes-prometheus-query.txt). Nao havia series de cache ou
  breaker no baseline.
- Prometheus DEPOIS:
  [p95](docs/evidencias/depois-p95-prometheus.png),
  [hit rate](docs/evidencias/depois-hit-rate-prometheus.png),
  [transicoes do breaker](docs/evidencias/depois-breaker-estados-prometheus.png) e
  [PromQL/janelas/resultados](docs/evidencias/depois-prometheus-queries.txt); a sequencia de
  miss/hits que forma a curva esta em [depois-hit-rate-warmup.txt](docs/evidencias/depois-hit-rate-warmup.txt).
- Jaeger:
  [cache hit](docs/evidencias/depois-jaeger-cache-hit.png),
  [short-circuit de partner-flaky](docs/evidencias/depois-jaeger-breaker-short-circuit.png) e
  [IDs e detalhes dos traces](docs/evidencias/depois-jaeger-traces.txt).
- Validacao: [saida de `go test ./...`](docs/evidencias/go-test.txt).

## Evidencias e como foram geradas

| Evidencia | Comando/consulta | Artefato | O que demonstra |
|---|---|---|---|
| ANTES, carga padrao | `docker compose up -d --build --wait`; `docker compose run --rm --build loadgen` no checkout original | [relatorio](docs/evidencias/antes-reproduce.txt) | Saida completa do gerador: baseline e 200 requisicoes/50 em voo |
| DEPOIS, carga padrao | `docker compose up -d --build --wait`; `docker compose run --rm --build loadgen` | [relatorio](docs/evidencias/depois-reproduce.txt) | Saida completa do gerador com os mesmos parametros |
| Serie temporal suplementar | `docker compose run --rm loadgen -requests 40 -concurrency 1 -baseline 0 -distinct 40 -duration 2m -tenant corretora-b` | [relatorio](docs/evidencias/depois-timeseries-load.txt) e [p95 Prometheus](docs/evidencias/depois-p95-prometheus.png) | p95 ao longo de uma amostra de riscos unicos; nao substitui a carga padrao |
| Testes | `go test ./...` (mesmo comando do alvo `make test`) | [saida](docs/evidencias/go-test.txt) | Todos os pacotes passaram |
| Trace de cache | `GET /api/traces?service=quotation-api&limit=1000&lookback=10m`; depois `/trace/<trace-id>` | [Jaeger](docs/evidencias/depois-jaeger-cache-hit.png) e [ID](docs/evidencias/depois-jaeger-traces.txt) | Evento de cache hit sem spans HTTP para parceiras |
| Trace de breaker | `GET /api/traces?service=quotation-api&limit=1000&lookback=10m`; depois `/trace/<trace-id>` | [Jaeger](docs/evidencias/depois-jaeger-breaker-short-circuit.png) e [ID](docs/evidencias/depois-jaeger-traces.txt) | `partner-flaky` curto-circuitada, sem span cliente para ela |
| Estados do breaker | PromQL e janela fixada no [arquivo de consultas](docs/evidencias/depois-prometheus-queries.txt) | [grafico Prometheus](docs/evidencias/depois-breaker-estados-prometheus.png) | Degraus temporais de `open`, `half_open` e `closed` |
| Hit rate | PromQL, janela e sequencia controlada em [consultas](docs/evidencias/depois-prometheus-queries.txt) e [registro](docs/evidencias/depois-hit-rate-warmup.txt) | [grafico Prometheus](docs/evidencias/depois-hit-rate-prometheus.png) | Serie temporal sobe de 0% a 80% conforme os hits se acumulam |
| p95 ANTES | PromQL e janela em [antes-prometheus-query.txt](docs/evidencias/antes-prometheus-query.txt) | [grafico Prometheus](docs/evidencias/antes-p95-prometheus.png) | p95 temporal do baseline na escala comparavel |
| p95 DEPOIS | PromQL e janela fixada no [arquivo de consultas](docs/evidencias/depois-prometheus-queries.txt) | [grafico Prometheus](docs/evidencias/depois-p95-prometheus.png) | p95 temporal apos a implementacao na mesma escala |

O alvo `make` nao esta instalado neste ambiente. Os comandos Docker e Go acima sao os equivalentes
diretos dos alvos `make reproduce` e `make test` definidos no Makefile.

## Com mais tempo

Para producao, priorizaria o registro imutavel de auditoria por cotacao apresentada, depois a
coordenacao/observabilidade do breaker em multi-replica e limites de concorrencia por parceira.
Tambem mediria o padrao real de recotacao antes de alterar o TTL ou usar a economia do laboratorio
no planejamento financeiro.

## Limites do PoC

O breaker e local ao processo; nao coordena replicas. Nao foram implementados retry, bulkhead,
limite de concorrencia, paralelizacao das parceiras nem armazenamento imutavel de auditoria.
O Compose usa segredo HMAC efemero se `CACHE_KEY_SECRET` nao for definido; producao deve fornece-lo
por um gerenciador de segredos. Veja [docs/sad.md](docs/sad.md) para operacao, recuperacao,
pressupostos de custo e requisitos ainda nao implementados.
