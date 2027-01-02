# Architecture

| Package | Rôle |
|---|---|
| `amoxtli` (racine) | Façade `Codex` : composition explicite (store + indexeurs), ingestion, recherche, backup |
| `model` | Modèle de domaine : Document, Section, Collection |
| `index` | Contrat `index.Index` + options de recherche |
| `index/bleve` | Backend plein-texte (bleve) |
| `index/sqlitevec` | Backend vectoriel (sqlite-vec + embeddings) : vec0 partitionné par collection |
| `index/postgres` | Backend hybride PostgreSQL (FTS `tsvector` + pgvector, fusion RRF) |
| `index/pipeline` | Index composite : fusion RRF pondérée par index + transformers (HyDE, Judge, dédup) |
| `retrieval` | Orchestration de récupération pilotée par le grounding (γ) : vérification, re-retrieval itératif, décomposition de requête, reranker LLM |
| `llmx` | Décorateurs `llm.Client` : `RetryClient` (retries à backoff + rate-limit optionnel), `CachingClient` (cache disque des embeddings et du chat seedé, nettoyé par `PruneCache`) |
| `index/testsuite` | Suite de conformité pour les implémentations de `index.Index` |
| `markdown` | Parsing/chunking markdown en sections |
| `internal/cdc` | Découpage défini par le contenu (sections markdown, chunks des sections trop longues) : une modification ne déplace que les coupures voisines |
| `sourcecode` | Parsing/chunking de code source en sections par déclaration (tree-sitter pur Go, métadonnées `type=code` / `language=<nom>`) |
| `convert` | Conversion de fichiers vers markdown (`pandoc`, `libreoffice`, `native`, `genai`, `vision`) |
| `vision` | Description d'images par LLM vision (`Describer`) + cache de descriptions indexé par contenu |
| `markdown/imagetext` | Enrichissement des images embarquées : description insérée par réécriture des octets source, inlining des médias locaux |
| `blob` / `blob/fs` / `blob/gorm` | Stockage des images adressé par contenu (`amoxtli://images/<hash>`) : interface + backend fichiers et backend base (SQLite/PostgreSQL), suite de conformance partagée (`blob/testsuite`) |
| `task` / `task/memory` / `task/gorm` | Exécution de tâches asynchrones : contrat `task.Runner`, runner en mémoire, runner persistant gorm (reprise au démarrage) |
| `ingest` / `ingest/gorm` | Pipeline d'ingestion + magasin de documents (SQLite ou PostgreSQL), index de références de blobs pour le ramasse-miettes |
| `ontology` / `ontology/extract` / `ontology/query` / `ontology/documents` / `ontology/suggest` / `ontology/yamlconfig` | Faits datés énoncés par les documents : schéma, règles d'extraction, requêtes, modèle générique, ébauche tirée du corpus, configuration YAML ([ontology.md](ontology.md)) |
| `backup` | Abstraction snapshot/restore (index, documents, blobs) |
| `eval` / `eval/hfqa` | Harnais d'évaluation de la pertinence (Recall@k / MRR / nDCG@k, segmentation par langue) + loader de jeux QA Hugging Face (format SQuAD) |
| `telemetry` | Intégration OpenTelemetry : tracer/meter partagés + instruments (latence recherche, coût LLM, descriptions d'images) |

## Découpage stable et réindexation

Réindexer un document modifié ne réembedde que les chunks dont le texte a
changé : le cache d'embeddings (`llmx.CachingClient`) est adressé par le
contenu exact de chaque chunk. Encore faut-il qu'une modification locale ne
change que les chunks voisins. Un remplissage glouton jusqu'à une taille
maximale ne le garantit pas : chaque coupure dépend de tous les blocs qui la
précèdent, et un article inséré en tête d'une longue section décale toutes les
coupures suivantes.

Le découpage est donc défini par le contenu (`internal/cdc`) :

- **Ancres.** Un bloc (paragraphe) sur deux, choisi par un hachage de son
  seul contenu, peut ouvrir un nouveau fragment dès que le fragment courant
  atteint la moitié de la taille maximale. Deux versions d'un texte se remettent
  à couper aux mêmes ancres juste après la modification.
- **Intitulés.** Un bloc court (≤ 12 mots, par exemple « Article L. 12 ») reste
  collé au bloc qu'il introduit : on ne coupe jamais juste après lui, et il ouvre
  le fragment suivant plutôt que de terminer un fragment plein.
- **Deux niveaux.** Le parseur markdown l'applique aux sections
  (`max_words_per_section`, en mots). Les index vectoriels l'appliquent aux
  sections qui dépassent la taille d'un chunk (en octets, coupures sur les
  lignes vides puis les sauts de ligne, fenêtres chevauchantes en dernier
  recours). Une section parente contient le texte de ses sous-sections, donc
  ses chunks recoupent les leurs : les textes identiques ne sont embeddés
  qu'une fois par indexation.

Sur 60 articles d'un même chapitre, insérer un article en tête réembedde 5
chunks sur 57, contre 59 sur 77 avec un découpage glouton et des fenêtres fixes.
En contrepartie, les sections sont plus petites en moyenne : une ancre peut
couper dès la moitié de `max_words_per_section` (*Le Horla* : 280 sections au
lieu de 205 à 200 mots maximum).

## Indexeurs personnalisés

Tout type implémentant `index.Index` peut être branché dans le pipeline, avec son poids relatif dans la fusion des scores :

```go
codex, err := amoxtli.New(ctx,
    amoxtli.WithStore(store),
    amoxtli.WithIndexers(
        amoxtli.Indexer{ID: "bleve", Index: bleveIdx, Weight: 0.4},
        amoxtli.Indexer{ID: "custom", Index: myIndex, Weight: 0.6},
    ),
)
```

La conformité se vérifie avec `index/testsuite.TestIndex`.

### Fusion des résultats et scores

Le pipeline fusionne les listes de résultats des différents indexeurs par **Reciprocal Rank Fusion** (RRF) : chaque indexeur contribue à une source (et à ses sections) une valeur inversement proportionnelle au rang où elle apparaît, pondérée par le poids de l'indexeur. La fusion est donc sensible au rang (un résultat classé 1er pèse plus qu'un 10e) et récompense le consensus entre indexeurs. Les scores fusionnés sont exposés sur `index.SearchResult` (`Score` au niveau source, `SectionScores` par section) : un consommateur peut seuiller, ré-ordonner ou brancher un reranker.

### Transformation de requête par-index (`index.Semantic`)

La transformation de requête est appliquée **par-index**. Chaque transformer se range dans l'une de trois portées :

| Portée | Marqueur | Destinataires | Exemple |
|---|---|---|---|
| Universelle (défaut) | aucun | tous les indexeurs | normalisation |
| Sémantique | `pipeline.SemanticQueryTransformer` | indexeurs déclarant `index.Semantic` | HyDE |
| Lexicale | `pipeline.LexicalQueryTransformer` | indexeurs ne la déclarant pas | traduction de requête |

Les deux jambes partent de la requête universellement transformée puis divergent : ce qui aide l'une dégrade régulièrement l'autre. L'expansion de requête aide le vectoriel et nuit au plein-texte ; inversement une traduction est le **seul** remède du lexical face à une requête dans une autre langue que le corpus (aucun analyseur ne fera correspondre `chien` à `dog`), alors qu'un embedder multilingue franchit déjà la barrière — mesuré sur SciFact, une requête française coûte 40 % du nDCG@10 au lexical contre 3 % au vectoriel (voir [performance-overview.md](performance-overview.md) § Écart cross-lingue).

`index/sqlitevec` déclare la capacité sémantique ; `index/bleve` (lexical) et `index/postgres` (hybride, gérant sa propre fusion lexical/vectoriel en interne) ne la déclarent pas. Les deux variantes sont calculées **paresseusement et au plus une fois**, depuis les jambes qui en ont besoin : chaque jambe n'attend que son propre aller-retour LLM, jamais celui de l'autre. Un pipeline sans indexeur sémantique ignore purement et simplement HyDE et son appel LLM — et symétriquement pour un pipeline sans indexeur lexical. Déclarer les deux marqueurs est contradictoire : le transformer n'est alors appliqué nulle part, et `pipeline.NewIndex` le signale au câblage.

### Métadonnées de documents et filtrage (`index.Filter`)

Un document peut porter des métadonnées arbitraires (`map[string]any` : auteur, tags, dates, ...) via la capacité optionnelle `model.WithMetadata`, attachées à l'ingestion (`WithIndexFileMetadata`) et persistées par le store gorm (colonne JSON). À la recherche, `WithSearchFilter(...)` restreint les résultats aux documents dont les métadonnées satisfont toutes les conditions du filtre — une conjonction de `index.Condition` construites avec `index.Eq/Ne/Gt/Gte/Lt/Lte/In/Exists/NotExists`. Le filtrage est évalué en Go contre les métadonnées rechargées depuis le store en une requête par lot (capacité `ingest.MetadataProvider`), donc uniformément quel que soit le backend d'index (les backends ignorent les métadonnées). Il s'applique après la fusion et avant la pagination.

#### Sémantique du filtre

La sémantique est **normative** et spécifiée sur le type `index.Filter` : elle
est le contrat que doit respecter toute implémentation, que le filtre soit
évalué en Go ou (à terme) poussé dans la requête d'un backend. La suite de
conformité partagée `index/filtertest` l'encode cas par cas ; c'est le test
différentiel qui empêche deux implémentations de diverger silencieusement.

- **Présence de clé** : une clé est présente dès qu'elle figure dans la map,
  quelle que soit sa valeur (y compris `null`). Tous les opérateurs sauf
  `Exists`/`NotExists` exigent la présence — **`Ne` compris** : `Ne("author",
  "x")` ne matche pas un document sans clé `author`. C'est la lecture « SQL
  NULL-like », choisie parce que c'est celle qu'un backend SQL peut exprimer
  fidèlement ; l'absence s'exprime avec `NotExists`.
- **Nombres** : tous les types numériques Go sont unifiés en `float64` des deux
  côtés et pour tous les opérateurs, donc `Eq("count", 3)` matche le `float64(3)`
  que produit le décodage JSON.
- **Dates** : les `time.Time` et les chaînes RFC 3339 sont canonicalisées en UTC
  à précision nanoseconde fixe, **à l'écriture comme sur l'opérande du filtre**.
  L'égalité devient une comparaison de chaînes exacte et l'ordre une comparaison
  lexicographique — qui, sur des dates canoniques, est l'ordre chronologique.
  Sans cette normalisation, `2024-01-02T10:00:00+02:00` se compare *après*
  `2024-01-02T09:00:00Z` alors qu'il lui est antérieur, et le push-down des
  opérateurs ordonnés sur dates devient impossible de façon fiable.
- **Chaînes** : comparaison exacte, sensible à la casse et aux accents. Le
  `unaccent` du plein-texte ne s'étend pas aux métadonnées.
- **Types mixtes** : comparer des valeurs de natures différentes ne matche
  jamais, sans jamais produire d'erreur (évaluation totale).
- **Conteneurs** : une valeur tableau ou objet est présente mais jamais égale ni
  ordonnable — `Eq("tags", "go")` ne matche pas `tags: ["go", "db"]`.
  L'appartenance à un tableau passe par `Any` : `Any("tags", "go", "rust")`
  matche `tags: ["go", "db"]`. Les éléments suivent les règles scalaires
  ci-dessus ; un élément conteneur ne matche jamais, une valeur scalaire non
  plus (`Any("tags", "go")` ne matche pas `tags: "go"`).
- **`In` et `Any` vides** : sans valeur, ils ne matchent rien, comme `IN ()` en
  SQL.
- **Clés réservées** : les clés préfixées par `_` (listes de contrôle d'accès,
  typiquement) sont stockées, indexées et filtrables comme les autres, mais
  jamais affichées : `model.PublicMetadata` les retire des sorties de la CLI et
  du serveur MCP.
- **Clés** : restreintes à `index.KeyPattern` (`^[A-Za-z0-9_-]{1,128}$`) et
  validées avant évaluation (`ErrInvalidFilterKey`). Les clés proviennent
  souvent d'une surface exposée (flags CLI, outil MCP `search`) ; la restriction
  garantit qu'elles restent exprimables sans risque comme chemin JSON dans
  n'importe quel backend.

Les règles de normalisation et de comparaison vivent dans un unique endroit,
`internal/filternorm`, partagé par l'évaluateur Go et le chemin d'écriture des
métadonnées, précisément pour qu'il n'y ait jamais deux implémentations à tenir
d'accord.

#### Sur-échantillonnage et pagination sous filtre

Le filtre étant évalué *après* la recherche, demander `k` candidats peut n'en
laisser aucun. Le Manager sur-échantillonne donc, puis élargit la fenêtre tant
qu'il n'a pas assez de survivants (`candidateFetchFactor = 3`, croissance ×3,
borne dure `maxCandidateFetch = 500`).

Deux propriétés gouvernent ce dimensionnement :

- **Déterminisme.** La fenêtre ne dépend que de la cible — `offset + taille de
  page + 1` — et jamais d'un état conservé entre les appels. Rejouer une page
  refait donc exactement la même requête et rend le même ordre, ce qui est la
  seule façon de garder une pagination stable en déploiement multi-instances
  (aucun état serveur à partager). L'offset est transporté par le curseur ; le
  « +1 » est le résultat de lookahead sans lequel une dernière page pleine
  serait indiscernable d'une page suivie d'autres.
- **Coût borné.** Une seule requête store par tour, pour les seuls documents pas
  encore jugés : les verdicts du filtre sont mémoïsés par source pour la durée
  de la recherche, si bien qu'élargir la fenêtre ne recharge jamais les
  métadonnées déjà lues. Le cache est local à la recherche — pas de cache global
  à invalider.

Le curseur transporte aussi une **empreinte du filtre** (`index.Filter` →
`CanonicalBytes` → SHA-256 tronqué). Un curseur repère une position dans *un*
ordre filtré : le rejouer sous un autre filtre rendrait des doublons ou des
trous, silencieusement. La reprise est donc refusée avec
`ingest.ErrCursorFilterMismatch` (réexporté `amoxtli.ErrCursorFilterMismatch`),
que le client traduit par « repartir de la première page ».

L'empreinte identifie ce qu'un filtre *sélectionne*, pas la façon dont il a été
écrit : conditions réordonnées, `3` au lieu de `3.0`, date exprimée dans un autre
fuseau ou valeurs de `In` permutées donnent la même empreinte — même
normalisation que l'évaluateur (`internal/filternorm`). Un filtre vide n'a pas
d'empreinte, si bien que les curseurs des recherches non filtrées restent
interchangeables.

⚠️ **Compromis assumé** : au-delà de `maxCandidateFetch`, le rappel sous filtre
très sélectif est **tronqué**. Un filtre ne retenant qu'un document sur mille
peut rendre une page courte alors que d'autres documents correspondent. C'est le
prix du filtrage hors de l'index : pour des filtres sélectifs sur de gros
corpus, privilégier un backend qui saura pousser le filtre dans sa requête
(`index.FilterableIndex`, ci-dessous). `WithSearchCandidatePoolSize` reste
disponible pour forcer une fenêtre fixe, qui ne s'adapte pas à la page. Seule
exception : avec un reranker, une fenêtre plus petite que celle du reranking
(`WithRerankWindow`) y est relevée et, sous filtre, élargie jusqu'à ce que la
fenêtre du reranking soit pleine de survivants (500 candidats au plus).

#### Push-down du filtre (`index.FilterableIndex`, ⚠ expérimental)

Filtrer après coup coûte la sémantique top-k, d'où le sur-échantillonnage
ci-dessus. Les backends capables d'appliquer le filtre **dans** leur requête
déclarent la capacité optionnelle
`index.FilterableIndex` (méthode `SearchFiltered`), et rendent alors `k`
résultats déjà filtrés.

La capacité est **une méthode dédiée, pas un champ `Filter` sur
`SearchOptions`** : un backend qui ignorerait silencieusement un tel champ
retournerait des résultats non filtrés que l'appelant croirait filtrés. Le
typage doit rendre cette corruption silencieuse impossible.

Deux règles encadrent la capacité :

- **Conformité obligatoire.** Un backend ne déclare `FilterableIndex` qu'après
  avoir passé `index/filtertest` contre sa propre traduction. C'est le test
  différentiel qui garantit que push-down et évaluation Go rendent les mêmes
  documents ; sans lui, un désaccord sur une clé absente ou un décalage horaire
  produirait des résultats dépendants du backend, sans rien faire échouer.
- **Détection via `index.AsFilterable`, jamais par assertion de type directe.**
  Une assertion `idx.(index.FilterableIndex)` échoue à travers un décorateur
  (logging, métriques, retry) qui ne redéclare pas la méthode. Tout décorateur
  d'`Index` doit donc soit redéclarer les méthodes de capacité qu'il veut
  exposer, soit implémenter `index.Unwrapper` (`Unwrap() Index`) — la même
  convention que `errors.Is`/`As`. `AsFilterable` et `IsSemantic` déballent
  cette chaîne (bornée, pour qu'un décorateur cyclique dégrade en « capacité
  absente » plutôt que de figer la recherche).

**`index/sqlitevec` et `index/postgres` implémentent la capacité.** Les deux
tiennent leur **propre copie des métadonnées** des documents (table dédiée,
clé : la source), écrite à chaque (ré)indexation et supprimée avec le document :
évaluer un filtre dans la requête impose que les valeurs y soient lisibles. Le
store reste la source de vérité, l'index en détient une copie dérivée,
canonicalisée par le **même** `internal/filternorm` — faute de quoi la
comparaison de dates, du texte côté SQL, divergerait. Les documents indexés
avant ces tables n'ont pas de ligne, ce que la traduction lit comme « aucune clé
présente » ; ils redeviennent filtrables à leur prochaine réindexation.

Chaque cast SQL est gardé par un test de type (`json_type` / `jsonb_typeof`) :
sans la garde, comparer une valeur texte comme un nombre lèverait une erreur SQL
là où la sémantique exige une simple absence de correspondance. Les clés sont
toujours des paramètres liés, jamais interpolées.

##### `index/postgres` (JSONB)

Le filtre est injecté dans **les deux jambes** — plein-texte et pgvector — avant
leur `LIMIT`, donc avant la fusion RRF interne. L'appliquer après la fusion
laisserait un filtre sélectif vider le top-k de chaque jambe, ce que la capacité
existe précisément pour éviter.

Deux pièges spécifiques à PostgreSQL, tranchés ici :

- **Pas de cast sur la donnée.** PostgreSQL ne garantit pas l'ordre d'évaluation
  des opérandes d'un `AND` : un `(metadata->>k)::numeric` pourrait s'exécuter
  *avant* la garde `jsonb_typeof` censée le protéger, et lever une erreur. La
  traduction compare donc du `jsonb` à du `jsonb` (`metadata->k > to_jsonb($n::numeric)`),
  ce qui déplace le cast sur le paramètre lié — le nôtre, toujours bien typé.
- **Collation binaire obligatoire.** PostgreSQL compare le texte avec la
  collation de la base ; une collation `en_US.UTF-8` ignore la ponctuation au
  niveau primaire, et une collation ICU non déterministe peut rendre `'a' = 'A'`.
  L'évaluateur Go compare des octets. Toutes les comparaisons de texte portent
  donc un `COLLATE "C"` explicite — c'est aussi ce qui rend l'ordre
  lexicographique des dates canoniques chronologique.

Le `LEFT JOIN` porte sur `dm.metadata` sans `COALESCE` : une ligne absente donne
`NULL`, tout opérateur JSON sur `NULL` donne `NULL`, et un prédicat `NULL` n'est
pas vrai — la sémantique « aucune clé présente » sort gratuitement, et l'index
GIN reste utilisable. Seul `NotExists` a besoin d'une branche `IS NULL`
explicite.

Un index GIN `jsonb_path_ops` couvre l'opérateur de containment ; les opérateurs
ordonnés scannent, ce qui est acceptable puisqu'ils s'appliquent aux lignes déjà
restreintes par la jambe plein-texte ou vectorielle.

##### `index/sqlitevec` (JSON1, schéma v3)

vec0 n'accepte pas de jointure externe dans sa contrainte KNN, mais il honore
`rowid IN (...)` **pendant** le scan. Le filtre est donc traduit en une
sous-requête de rowids éligibles injectée dans la requête KNN : les k plus
proches voisins sont choisis *parmi* les documents éligibles. C'est ce qui en
fait un vrai push-down et non un post-filtrage déguisé. La table
`document_metadata` fait partie du snapshot (`backup`/`restore`), sans quoi une
restauration rendrait l'index non filtrable.

##### Intégration au pipeline : tout ou rien

Le pipeline fusionne les listes de ses indexeurs. Il ne peut donc promettre une
liste intégralement filtrée que si **chacune** de ses jambes applique le filtre :
une seule jambe non filterable suffirait à faire remonter des résultats non
filtrés que l'appelant croirait filtrés — exactement la corruption silencieuse
que la capacité existe pour empêcher.

`pipeline.Index` déclare donc `Filterable() bool`
(`index.ConditionallyFilterable`, consultée par `AsFilterable` comme
`Semantic()` l'est pour la transformation de requête) : vrai seulement si toutes
les jambes sont filterables. Concrètement, une configuration **sqlitevec seul**
ou **postgres seul** pousse le filtre ; une configuration **bleve + sqlitevec**
ne le pousse pas et retombe intégralement sur le filtrage Go, puisque bleve ne
déclare pas la capacité (choix documenté : indexer des champs de métadonnées
dans bleve imposerait de déclarer le mapping à la création et de réindexer à
chaque changement de schéma).

Quand le push-down est disponible, le Manager appelle `SearchFiltered` et **ne
recharge aucune métadonnée** : ni sur-échantillonnage, ni second tour, ni requête
store par page. C'est le contrat de `FilterableIndex` — garanti par la suite de
conformité — qui autorise à faire confiance au backend plutôt qu'à revérifier
son travail.

##### Parité de qualité mesurée (`eval`)

Le résultat observable ne doit pas dépendre de l'endroit où le filtre est
appliqué. `TestPushdownEvalParity` (dans `eval/`) le mesure sur le harnais
d'évaluation : un corpus de 120 documents, six filtres (dont clé absente,
inégalité, plage, conjonction), et **le même backend parcouru deux fois** — une
fois tel quel, une fois enveloppé dans un décorateur opaque qui masque la
capacité et force ainsi le repli Go.

Envelopper le même index plutôt que comparer deux backends est ce qui isole la
variable : moteur, classement et jeu de données identiques, seule change la voie
du filtrage. L'exigence est donc l'**égalité stricte** des nDCG et des rappels —
pas seulement leur proximité — agrégés *et* par requête, deux écarts opposés
pouvant s'annuler dans une moyenne.

Le test a été validé par mutation : inverser la traduction SQL de `NotExists`
le fait échouer en désignant les requêtes fautives.

### Reranking (`ingest.Reranker`)

`WithReranking()` insère un reranker LLM (`retrieval.NewLLMReranker`) dans le pipeline de recherche : il réordonne les candidats fusionnés (et filtrés) par pertinence à la requête, réutilisant le budget `WithMaxTotalWords` pour borner le prompt. Contrairement au Judge (qui filtre), le reranker ne fait que réordonner. Il s'exécute après le filtrage métadonnées et avant la pagination, donc l'ordre reranké est celui exposé et encodé dans les curseurs.

### Index vectoriel sqlite-vec : partition et scan en Go

La recherche est un **scan exhaustif** et exact (pas d'index ANN). Deux leviers
en bornent le coût :

- **Partition par collection** (schéma v2) : une ligne vec0 par
  (chunk × collection), la collection étant la *partition key* vec0. Une
  recherche filtrée ne scanne que les lignes de sa collection **et garantit k
  résultats issus de la collection** — l'ancien filtre post-KNN pouvait en
  retourner silencieusement moins (les k voisins globaux pouvaient vivre
  ailleurs). Les chunks sans collection vivent dans la partition `''` ; une
  recherche non filtrée scanne toutes les partitions et déduplique les chunks
  multi-collections. La table `embeddings_vec_map` relie les rowids vec0 aux
  chunks (`embeddings_id`) avec un index classique. La migration v1→v2 est
  automatique à l'ouverture : les blobs existants sont **re-liés, pas
  re-calculés**.
- **Scan en Go sur des vecteurs gardés en mémoire** (`index/sqlitevec/scan.go`).
  Une requête KNN de vec0 passe l'essentiel de son temps à relire les vecteurs
  dans la base. vec0 reste le stockage, mais ses blocs (jusqu'à 1 024 vecteurs
  contigus) sont lus directement dans ses tables internes, puis conservés d'une
  recherche à l'autre. Chaque recherche relit la liste des lignes de chaque bloc
  et la compare à celle du bloc en mémoire : comme un rowid n'est jamais
  réattribué, une liste identique garantit des vecteurs identiques. Le cache
  reste donc exact quand un autre processus écrit dans le fichier.

  Mesuré à k = 40, une fois le cache chargé : 1,7 ms au lieu de 10 ms sur 5 315
  chunks en 1024 dimensions, et environ 5 fois plus rapide sur 100 000 chunks
  quand le cache les contient tous. La première recherche d'un processus coûte
  autant qu'avec vec0. `TestScanMatchesVec0` compare les résultats à ceux de
  vec0.

  Le budget (`cache_size`, 64 Mio par défaut) correspond à environ 16 000
  vecteurs en 1024 dimensions. Au-delà, les blocs restants sont relus à chaque
  recherche. Le ramasse-miettes de Go peut laisser le processus occuper jusqu'au
  double de ce budget ; `GOMEMLIMIT` permet de le contenir. Sur 100 000 chunks
  en 1024 dimensions, le processus occupe environ 170 Mo avec 64 Mio de budget
  et 420 à 480 Mo avec 256 Mio, contre 110 Mo avec le KNN de vec0.

  La CLI ne garde les vecteurs que dans `amoxtli mcp`. Une commande ponctuelle
  s'arrêterait avant de profiter du cache, et sans lui sa recherche est plus
  rapide : 9 ms au lieu de 12 avec vec0 sur 5 261 chunks, 126 ms au lieu de 168
  sur 100 000.

Une présélection sur des vecteurs quantifiés en binaire (`coarse_quantization`)
a existé et a été retirée. Le build WASM de sqlite-vec tronque chaque mot de
64 bits à 32 dans la distance de Hamming, et perdait donc des résultats (76 %
des 40 plus proches voisins retrouvés sur SciFact en bge-m3, contre 94 % avec
une distance correcte, requêtes synthétiques). Elle n'était pas plus rapide non
plus : le re-scoring par rowid la rendait environ 8 fois plus lente que le scan
direct à 5 000 chunks, et équivalente à 100 000. La colonne `embedding_coarse`
reste dans le schéma, sans être lue : vec0 ne sait pas supprimer une colonne.

### Coût LLM par recherche

Chaque étage LLM optionnel ajoute un appel réseau (latence et facturation) à
**chaque** recherche. Ordres de grandeur par configuration, hors cache :

| Configuration | Appels chat | Appels embeddings |
|---|---|---|
| Plein-texte seul (pas de `llm`) | 0 | 0 |
| + embeddings (index vectoriel) | 0 | 1 (requête) |
| + `llm.chat` (défauts : HyDE + Judge) | 2 | 1 |
| + `grounding_check` (remplace le Judge) | 2 | 1 |
| + `reranking` | 3 | 1 |
| Recherche itérative (`--deep`, décomposition + N sous-requêtes + reformulation) | 4 et plus | 1 + N |

Le prompt du Judge / reranker / évaluateur est borné par `WithMaxTotalWords`
(défaut 8000 mots, soit 14k à 24k tokens selon le corpus : les tableaux, le code
et les identifiants de section pèsent plus que la prose) et par section via
`WithMaxWordsPerSectionInPrompt` (défaut 200 mots) — c'est le poste de coût
dominant d'une recherche avec chat configuré. Trois leviers l'amortissent :

- le **cache persistant** (`llmx.CachingClient`, activé par défaut dans la
  CLI) absorbe les embeddings répétés *et* les complétions seedées (HyDE,
  Judge) : répéter une requête identique ne coûte aucun appel ;
- un **client par étage** (`WithStageLLMClient` / `llm.stages`) permet de
  pointer HyDE et le Judge vers un petit modèle rapide ;
- HyDE n'est appliqué qu'aux indexeurs sémantiques (ignoré sans eux) et
  s'exécute **en parallèle** de la branche lexicale, pas avant elle.

Sur la **qualité** apportée par ces étages, voir les résultats de référence dans
[evaluation.md](evaluation.md#résultats-de-référence-profils-de-récupération) :
l'embedder domine, HyDE apporte un gain modeste et dépendant du modèle chat, et
le grounding s'applique par défaut en mode `demote` (préserve le rappel) —
détails dans [grounding.md](grounding.md#mode-dapplication--demote-défaut--filter).

### Pipeline d'ingestion d'un fichier

`IndexFileHandler` fait converger tout fichier vers du markdown avant parsing —
c'est ce qui permet d'ajouter des sources sans toucher aux index :

```
fichier                                                          progression
  │
  ├─ .md natif ─────────────────────────────────────────────┐        0.05
  ├─ code source (.go, .py…) ──────────────► sourcecode.Parse│        0.05
  └─ autre ──► convert.Routed ──► markdown ─────────────────┤        0.01 → 0.05
               (vision, genai, pandoc, libreoffice, native) │
                                                            ▼
                                    imagetext.Enrich (facultatif)  0.05 → 0.10
                                    description des images
                                    embarquées, insérée en texte
                                                            │
                                                            ▼
                                        markdown.Parse (sections)      0.10
                                                            │
                                                            ▼
                                        store.SaveDocuments + index    → 1.0
```

L'enrichissement des images s'insère entre la lecture du contenu et le parsing
(`ingest/index_file.go`), donc **après** toute conversion : il s'applique
uniformément au markdown natif et à la sortie de pandoc, LibreOffice ou de l'OCR
GenAI. Les fichiers routés vers `sourcecode.Parse` en sont exclus. Il est activé
par `amoxtli.WithImageEnrichment(...)` (option `nil` = comportement inchangé),
et le répertoire de résolution des chemins d'images relatifs est dérivé de la
source `file:` de la tâche — le répertoire du fichier *original*, pas celui de
la copie temporaire sur laquelle travaille le handler. Voir
[images.md](images.md).

#### Découpage en sections

`markdown.Parse` ouvre une section à chaque titre et la range sous le titre
précédent de niveau plus haut (un `##` sous le dernier `#`). Il compte ensuite les mots de la section courante à
chaque bloc ajouté. Quand elle atteint `MaxWordPerSection` (250 par défaut,
`markdown.WithMaxWordPerSection`), il ouvre une nouvelle section juste après le
bloc qui a fait déborder la précédente. Ce bloc reste donc dans la section
qu'il a remplie, qui peut dépasser la limite.

Un titre n'est jamais coupé en deux. S'il fait à lui seul plus de
`MaxWordPerSection` mots, ce qui arrive avec un paragraphe docx stylé en titre
puis converti par pandoc, le découpage tombe à la fin de sa ligne et le bloc
suivant ouvre sa propre section.

Une section ouverte par le découpage peut rester vide. C'est le cas quand le
bloc qui a rempli la précédente termine le document, ou quand un titre de même
niveau ou de niveau plus haut le suit. `markdown.Parse` retire ces sections une
fois le document parcouru, comme celles qui couvrent exactement la plage de
leur parent. La section racine reste toujours, même vide : un document sans
texte garde ainsi une section.

La plage d'une section couvre celles de ses sous-sections, et son contenu
inclut donc le leur. La section racine couvre tout le document. Après le
découpage d'un titre long, la section du titre contient aussi le bloc suivant,
alors que ce bloc a sa propre sous-section.

Chaque section porte sa branche, la liste des identifiants de ses ancêtres
suivie du sien. `ingest/gorm` l'enregistre telle quelle.

### Runner de tâches persistant (`task/gorm`)

L'ingestion (`IndexFile`, `Reindex`, `CleanupIndex`) est asynchrone : elle
planifie une tâche exécutée par un `task.Runner`. Par défaut le runner est en
mémoire (`task/memory`) — un redémarrage perd les tâches en attente. Le package
`task/gorm` fournit un runner **persistant** adossé à la même base que le store
(SQLite ou PostgreSQL), activé par `amoxtli.WithPersistentTasks(stagingDir)`.

Chaque tâche est sérialisée via son `json.Marshaler` et persistée (table
`amoxtli_tasks`) dès la planification. Au démarrage (`Run`), le runner **reprend**
le travail persisté : les tâches laissées `running` par un process interrompu
sont d'abord remises `pending` en une passe groupée *avant* le démarrage des
workers (à cet instant aucune tâche du process courant n'est encore en cours, donc
seuls de vrais orphelins sont touchés), puis toutes les `pending` sont ré-enfilées
et reconstruites via les `task.Factory` enregistrées (`RegisterFactory`, câblées
par `Manager.RegisterHandlers` pour les trois types d'ingestion). Un **claim
atomique** — transition `pending → running` gardée par `WHERE status = 'pending'`
et vérifiée sur `RowsAffected` — garantit qu'une tâche enfilée deux fois
(planifiée puis reprise, ou reprise par plusieurs runners partageant la base) ne
s'exécute qu'une seule fois. Les transitions d'état et l'état terminal sont
persistés immédiatement ; la progression intermédiaire est écrite de façon
throttlée pour ne pas marteler la base.

La reprise d'une tâche `IndexFile` suppose que son fichier mis en attente survive
au redémarrage : `WithPersistentTasks` épingle donc le répertoire de staging à un
chemin **stable** (`WithManagerStagingDir`), non supprimé à l'arrêt, au lieu du
répertoire temporaire éphémère par-process utilisé par défaut. Les handlers
d'ingestion sont idempotents (suppression par source puis ré-écriture), une tâche
reprise depuis le début est donc sûre.

### Harnais d'évaluation (`eval`)

Le package `eval` mesure objectivement la qualité de récupération. Ses fonctions
de métriques sont pures et testables sans LLM : `RecallAtK` (fraction des
documents pertinents dans le top-k, ensembliste — dégénère en binaire pour une
cible unique), `ReciprocalRank` (moyenné en MRR) et `NDCGAtK` (nDCG à relevance
binaire, sensible au rang exact contrairement au recall). Un jeu golden (`query
→ sources pertinentes`) se charge depuis un JSON (`LoadDataset`) ; `Evaluate`
le déroule à travers un `Retriever` et agrège Recall@k / MRR / nDCG@k par cut-off
et par requête. Le contrat `Retriever` est découplé du `Codex` — n'importe quelle
implémentation de récupération est notable — et `FromSearchResults` adapte
`Codex.Search` (identifiant = `Source` du résultat). Les requêtes portent une
langue (`Lang`) et des tags ; `Report.ByLang()` (et le plus général
`BySegment`) ré-agrège les métriques par segment, pour l'analyse par langue ou
type de requête.

Pour l'évaluation **en conditions réelles**, le sous-package `eval/hfqa` charge
un jeu QA extractif au **format JSON SQuAD** — partagé par des datasets Hugging
Face multilingues sur de vrais documents (PIAF en français, SQuAD en anglais,
squad_es en espagnol, MLQA, XQuAD) — et le transforme en benchmark de
récupération de passages : chaque paragraphe unique devient un document, chaque
question une requête dont la source pertinente est son paragraphe d'origine. Le
test gated `TestEvaluateRealWorld` (activé par `AMOXTLI_EVAL`, piloté par
variables d'environnement) indexe le corpus et logge le rapport global puis par
langue ; il tourne en lexical pur (bleve, sans LLM) par défaut, ou en fusion
hybride si un endpoint d'embeddings est configuré. Voir
[docs/evaluation.md](evaluation.md).

### Observabilité (`telemetry`)

L'instrumentation OpenTelemetry est **toujours active mais gratuite** : sans
provider installé, les providers no-op globaux d'OTel absorbent spans et mesures.
Le package `telemetry` expose un tracer et un meter partagés sous un scope
d'instrumentation unique, plus des instruments créés paresseusement : latence de
recherche, nombre de résultats, pour les appels LLM le nombre d'appels, la
latence et les tokens (prompt/completion), et pour la description d'images le
nombre de descriptions (par issue), leur latence et les hits/misses du cache
dédié. `Codex.Search` ouvre un span (longueur
de requête, nombre de résultats — jamais le texte de la requête). Le décorateur
`llmx.ObservableClient` instrumente un `llm.Client` (spans + métriques, dérivant
les tokens de complétion depuis `Usage()`) ; l'option `WithObservability()`
l'applique automatiquement au client LLM du `Codex` (HyDE, Judge, grounding,
reranker). Les embeddings émis par un index construit par l'appelant
(sqlitevec/postgres) ne sont pas couverts par cette option — l'appelant peut
envelopper lui-même son client avec `llmx.NewObservableClient`.

### Pagination par curseur

La recherche est paginée par curseur opaque. `Codex.SearchPage(...)` renvoie une page de résultats (`WithSearchMaxResults` = taille de page) et un `NextCursor` ; l'appel suivant reprend via `WithSearchCursor(cursor)`. Le curseur ancre sur la source du dernier résultat renvoyé (unique après fusion). La pagination est stable tant que l'ordre l'est (fusion RRF déterministe, ou reranking déterministe) : un contenu strictement identique produit des scores à égalité que bleve ordonne de façon non déterministe, seul cas où la pagination peut dériver. `Codex.Search(...)` reste l'entrée simple mono-page (le filtrage et le reranking s'y appliquent toujours).
