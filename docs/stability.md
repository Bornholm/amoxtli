# Stabilité de l'API

Amoxtli suit le [versionnage sémantique](https://semver.org/lang/fr/). Ce
document décrit ce qui est couvert par cette garantie et la politique de
compatibilité pendant la série `0.x`.

## Série `0.x` (actuelle)

Tant que la version majeure est `0`, l'API n'est **pas figée** : une version
mineure (`0.1 → 0.2`) peut introduire des changements incompatibles. Ils seront
toujours :

- accompagnés, quand c'est raisonnable, d'une période de dépréciation (l'ancienne
  API reste, marquée `Deprecated:`, pendant au moins une version mineure).

Les versions **correctives** (`0.1.0 → 0.1.1`) ne contiennent que des
corrections rétro-compatibles.

## Surface publique couverte

La garantie de compatibilité, une fois en `1.x`, portera sur :

- le package racine `amoxtli` : `Codex`, `New`, les `Option`, les types d'options
  de recherche et d'ingestion ;
- les contrats inter-couches : `index.Index` (+ `index.SearchResult`,
  `index.Filter`, `index.Semantic`), `ingest.Store`, `task.Runner` /
  `task.PersistentRunner`, `model.*`, `retrieval.EvidenceEvaluator`,
  `backup.Snapshotable` ;
- les constructeurs des backends fournis (`index/bleve`, `index/sqlitevec`,
  `index/postgres`, `ingest/gorm`, `task/memory`, `task/gorm`) ;
- les décorateurs `llmx`, le harnais `eval` et le scope d'instrumentation
  `telemetry`.

## Hors garantie

Ne font **pas** partie de la surface stable et peuvent changer à tout moment :

- tout ce qui est sous `internal/` (non importable) ;
- les détails d'implémentation exposés « pour usage avancé » (`Codex.Manager()`,
  `Codex.Index()`) ;
- le format de sérialisation interne des tâches persistées (`task/gorm`) — la
  reprise est garantie au sein d'une même version, pas entre versions ;
- le format des snapshots `backup` au-delà de la frontière de version encodée
  (`snapshot-v1`) ;
- le comportement exact des composants LLM (prompts, seuils), qui relève de la
  qualité et non du contrat de type ;
- la capacité `index.FilterableIndex`, ses helpers (`index.AsFilterable`,
  `index.ConditionallyFilterable`) et la convention `index.Unwrapper` pour les
  décorateurs. Elles sont implémentées par `index/sqlitevec` et `index/postgres`,
  intégrées au pipeline et couvertes par la suite de conformité partagée
  (`index/filtertest`) ainsi que par une parité de qualité mesurée sur le
  harnais `eval` ; elles restent néanmoins **hors garantie** jusqu'à la
  prochaine version mineure, le temps d'un usage réel. Les tables de métadonnées
  ajoutées par ces deux backends (`document_metadata`,
  `amoxtli_document_metadata`) suivent le même statut : elles se remplissent à
  la (ré)indexation, un index antérieur reste lisible mais ses documents ne sont
  filtrables qu'après réindexation ;
- l'ontologie, **expérimentale** : `ontology` et ses sous-packages,
  `WithOntology`, `Codex.QueryFacts`, `Codex.Entities`, `Codex.RebuildFacts`,
  `Codex.SuggestOntology`, `WithSearchFacts`, le langage de requête et les tables
  `document_facts` et `fact_entities`. Les faits sont dérivés des documents : `RebuildFacts` suffit
  à les refaire après un changement.

## Changements de comportement à surveiller

- **Hoisting du frontmatter markdown.** `markdown.Parse` remonte désormais
  *toutes* les clés scalaires du frontmatter dans les métadonnées du document
  (auparavant seule `source` était lue). Un document markdown à frontmatter déjà
  indexé verra donc ses métadonnées changer à la réindexation — de nouvelles
  clés apparaissent, filtrables via `WithSearchFilter`. Les métadonnées fournies
  à l'ingestion continuent d'écraser celles du parseur. C'est le mécanisme par
  lequel le convertisseur d'images injecte `type=image` (voir
  [images.md](images.md)).
- **Listes et clés réservées du frontmatter.** `markdown.Parse` remonte aussi les
  listes de valeurs simples (`tags: [a, b]`), filtrables avec `index.Any`. Il
  ignore en revanche les clés réservées, préfixées par `_` : le contenu d'un
  document ne doit pas pouvoir fixer ses propres droits d'accès. Une application
  qui comptait sur une clé réservée du frontmatter doit la fournir à
  l'ingestion. Jusqu'ici, une clé réservée à valeur simple (`_acl: x`) était
  acceptée : un document déjà indexé peut donc en porter une. Elle ne disparaît
  que lorsque son fichier est de nouveau analysé. `reindex` ne relit pas les
  fichiers et `add` ignore ceux qui n'ont pas changé : supprimez ces documents,
  puis indexez-les de nouveau.
- **Branches des sections markdown.** Jusqu'ici, `markdown.Parse` pouvait
  remplacer le dernier identifiant de la branche d'une section par celui d'une
  section sœur. Seuls les documents dont le premier titre n'ouvre pas le
  fichier étaient touchés, par exemple quand du texte le précède. Les sections
  déjà enregistrées gardent leur branche fausse jusqu'à la réindexation du
  document.
- **Plage inversée dans `Chunk`.** `model.Document.Chunk` renvoie maintenant
  une erreur quand `start` dépasse `end`, au lieu de paniquer. Les quatre
  implémentations fournies le font, et `model/testsuite.TestChunk` vérifie ce
  contrat pour une implémentation tierce.
- **Sections markdown vides.** `markdown.Parse` ne produit plus de section
  vide après un découpage par nombre de mots. Un document réindexé peut donc
  compter moins de sections qu'avant. Sur les documents de test, il en perd une
  ou deux (203 sections au lieu de 205 pour `le_horla.md`). `index/bleve` et
  `index/postgres` ignorent aussi une section dont le contenu n'est fait que de
  blancs, comme le faisait déjà `index/sqlitevec`.
- **Quantization binaire de `index/sqlitevec`.** `WithCoarseQuantization` et la
  clé `index.vector.coarse_quantization` sont acceptées mais n'ont plus d'effet,
  et le champ `Options.CoarseQuantization` disparaît. La recherche passe toujours
  par le scan direct, qui retrouve les résultats que cette option perdait (voir
  [architecture.md](architecture.md)). Aucune réindexation n'est nécessaire.
- **Mémoire de `index/sqlitevec`.** Les vecteurs parcourus restent en mémoire
  entre les recherches, jusqu'à 64 Mio par index. `WithVectorCacheSize` règle
  ce budget, une valeur négative le désactive. Les résultats et le format des
  index ne changent pas.
- **Erreurs de `index/sqlitevec`.** Une recherche dont l'embedding est trop court,
  nul ou non fini échoue au lieu de renvoyer des résultats sans distance valable.
  `Close` attend les opérations en cours ; les suivantes renvoient `ErrClosed`.
- **Mots vides dans `index/bleve`.** Une question dans une autre langue que
  l'anglais ne trouve plus les documents qui ne partagent avec elle que des mots
  vides de sa langue (« de », « la ») : elle peut donc renvoyer moins de
  résultats, ou aucun. Un mot de la liste qui a aussi un sens propre (« été »)
  n'est cherché que si la requête ne contient que des mots vides. Dans une
  requête en plusieurs langues, un mot vide de l'une est aussi ignoré dans les
  autres (« an », mot vide allemand, dans « une fois par an »), sauf s'il n'est
  vide qu'en anglais. Seules les requêtes changent, aucune réindexation n'est
  nécessaire. La langue d'une requête de deux ou trois mots est difficile à
  reconnaître : « plan de charge » passe pour du norvégien, et « de » est alors
  cherché. Indiquez les langues du corpus avec `bleve.WithLanguages("fr", "en")`,
  ou `index.fulltext.languages` pour la CLI.
- **Texte des documents indexés de nouveau.** `SetDocumentCollections`, `Reindex`
  et `Restore` donnent maintenant aux index le même texte que la première
  indexation. Ils leur donnaient le Markdown tel qu'il est enregistré : les
  données des images intégrées (`data:`) devenaient cherchables, et les
  embeddings des sections avec un tableau étaient recalculés malgré le cache.
  Les documents déjà passés par une de ces opérations gardent ce texte dans les
  index jusqu'à la prochaine réindexation, qui recalcule les embeddings absents
  du cache. Le code source n'est pas concerné.
- **Fin des tableaux dans `markdown.Parse`.** Une section qui se termine par un
  tableau comprend maintenant la barre qui ferme sa dernière ligne. Les coupures
  ne changent pas de place, mais une section coupée entre deux lignes d'un
  tableau ne commence plus par cette barre : son embedding est recalculé quand le
  document est analysé de nouveau.
- **Tableurs dans la CLI.** `add` et `sync` indexent maintenant les `.xlsx`,
  `.xlsm`, `.ods` et `.xls`, qu'ils ignoraient, et les `.doc` et `.txt` même sans
  pandoc ni LibreOffice. Le premier `sync` après la mise à jour les ajoute donc à
  l'index, et calcule leurs embeddings. `converter.native.enabled: false`, ou une
  règle dans `.amoxtlignore`, l'évite. La bibliothèque ne change rien sans
  `convert/native`.
- **Extensions en majuscules.** Un fichier comme `RAPPORT.DOCX` était retenu par
  `sync`, puis échouait à l'indexation. Il est maintenant converti.

## Contraintes de dépendances

Le backend `index/sqlitevec` impose deux versions précises
(`ncruces/go-sqlite3` v0.23.0 et `wazero` ≥ v1.9.0) documentées dans
[sqlite.md](sqlite.md). Elles font partie du contrat d'installation de ce
backend et ne changeront pas sans note explicite dans le CHANGELOG.
