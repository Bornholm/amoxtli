# Backend PostgreSQL

`index/postgres` combine le FTS natif (`tsvector` + `unaccent`, configuration de langue détectée automatiquement) et pgvector (KNN cosinus, index HNSW), fusionnés par Reciprocal Rank Fusion. Sans client LLM, il fonctionne en plein-texte seul. La base doit disposer des extensions `vector` et `unaccent` (images Docker [`pgvector/pgvector`](https://hub.docker.com/r/pgvector/pgvector)).

Le magasin de documents et l'index peuvent tous deux vivre dans la même base, pour un déploiement **entièrement PostgreSQL** sans aucun stockage local :

```go
dsn := "postgres://user:pass@localhost:5432/kb?sslmode=disable"

store, err := gorm.NewPostgresStore(ctx, dsn) // ingest/gorm
defer store.Close()

pool, err := pgxpool.New(ctx, dsn) // possédé par l'appelant
defer pool.Close()
pg := postgres.NewIndex(pool, llmClient) // client LLM nil = plein-texte seul

codex, err := amoxtli.New(ctx,
    amoxtli.WithStore(store),
    amoxtli.WithIndexers(amoxtli.Indexer{ID: "postgres", Index: pg, Weight: 1.0}),
)
```

Voir [`example/postgres`](../example/postgres/main.go) pour un exemple complet et exécutable.

## Poids des deux jambes

La fusion RRF interne donne par défaut le même poids aux deux jambes : un chunk classé au rang r par une jambe reçoit 1 / (60 + r). `WithLegWeights` pondère chaque jambe :

```go
pg := postgres.NewIndex(pool, llmClient, postgres.WithLegWeights(0.3, 0.7)) // plein-texte, vecteur
```

Seul le rapport entre les deux poids change l'ordre : 0,5 / 0,5 classe comme 1 / 1. Un poids nul saute la jambe (et, pour la jambe vectorielle, l'appel d'embeddings) ; sans jambe vectorielle, la jambe plein-texte tourne toujours. Une fusion égale laisse la jambe la plus faible faire reculer les chunks que l'autre classe en tête : quand le modèle d'embeddings est le plus fort, un poids vers 0,3 / 0,7 récupère l'essentiel de cette perte. Le bon rapport dépend du corpus et du modèle : il se mesure sur des questions dont on connaît la réponse.

En CLI :

```yaml
index:
  driver: postgres
  postgres:
    fulltext_weight: 0.3
    vector_weight: 0.7
```

`index.postgres.weight` reste le poids de l'index entier face aux autres indexeurs du pipeline, pas celui des jambes.

## Table `blobs` (images)

Quand le stockage des images est actif (`images.store: database`, ou `auto` avec un magasin PostgreSQL), `blob/gorm` crée une table `blobs` dans la **même base** — une seule connexion, un seul serveur à sauvegarder :

| Colonne | Type | Rôle |
|---|---|---|
| `hash` | `text` (clé primaire, 64 car.) | `hex(sha256(contenu))` : le contenu *est* la clé |
| `mime_type` | `text` | type média servi tel quel par MCP |
| `size` | `bigint` | taille en octets |
| `data` | `bytea` | le contenu |
| `created_at` | `bigint` | horodatage d'insertion |

Le mapping `[]byte` → `bytea` est celui de gorm par défaut, sans tag spécifique au dialecte : la même définition donne un `BLOB` en SQLite, et la [suite de conformance](../blob/testsuite) est exécutée sur les deux moteurs pour le vérifier.

L'insertion est un `ON CONFLICT DO NOTHING` sur le hash : deux ingestions simultanées de la même image ne se marchent pas dessus.

**Sauvegarde.** La table est incluse dans les sauvegardes SQL natives du serveur (`pg_dump`) comme n'importe quelle autre — c'est l'intérêt du choix « tout PostgreSQL ». Le snapshot applicatif (`amoxtli backup`) l'inclut également, sous l'identifiant de partie `blobs-v1`, ce qui permet en plus de migrer entre backends (`fs` ↔ `database`).

**Table `document_blobs`.** Le magasin de documents tient en parallèle un index
`document_blobs (document_id, hash)`, maintenu dans la même transaction que
`SaveDocuments` et supprimé en cascade avec le document. Il donne l'ensemble des
blobs vivants au ramasse-miettes en un `SELECT DISTINCT hash` indexé, sans lire
le contenu des documents. Il est entièrement dérivé : le reconstruire revient à
réindexer, et sa cohérence est verrouillée par un test différentiel contre
`blob.ScanHashes`.

**Volumétrie.** Chaque image décrite occupe une ligne `bytea` : à surveiller sur un corpus riche en images. Les parades sont `images.max_size` (10 Mio par défaut), la déduplication par hash (une image partagée n'est stockée qu'une fois) et le ramasse-miettes de la tâche de nettoyage, qui supprime les blobs qu'aucun document ne référence plus.

## Plusieurs instances isolées dans une même base

Plusieurs `Codex` peuvent partager une base PostgreSQL en restant isolés : chacun se connecte avec son propre `search_path`, dont le premier schéma reçoit ses tables. Toutes les requêtes utilisent des noms non qualifiés, donc chaque instance ne voit que son schéma.

```text
postgres://user:pass@host/db?sslmode=disable&search_path=org_a%2Cpublic
```

Le même DSN sert au store (`gorm.NewPostgresStore`), au pool de l'index (`pgxpool.New` puis `postgres.NewIndex`) et donc au runner de tâches persistant, qui partage la connexion du store.

Deux précautions :

- **Extensions** : `vector` et `unaccent` doivent exister avant la première migration, dans un schéma commun à tous les `search_path` (`public` ci-dessus). Sinon la migration de l'index les crée dans le schéma de la première instance, où les autres ne les voient pas.
- **Schémas** : le schéma de chaque instance doit exister (`CREATE SCHEMA org_a`) ; la migration ne le crée pas.

`TestPostgresSchemaIsolation` (`AMOXTLI_TEST_POSTGRES=1`) vérifie cette isolation : documents, collections et tables restent propres à chaque schéma.
