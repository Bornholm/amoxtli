# CLI `amoxtli`

Le binaire `amoxtli` expose la bibliothèque sous forme d'outil en ligne de
commande : il indexe des fichiers locaux dans un espace de travail par projet
(un répertoire `.amoxtli/`), effectue des recherches et sert un serveur MCP
pour les agents LLM.

## Installation

```bash
go install github.com/bornholm/amoxtli/cmd/amoxtli@latest
# ou, depuis le dépôt :
make build   # produit dist/amoxtli
```

Sur Arch Linux et ses dérivées, le paquet
[`amoxtli-bin`](https://aur.archlinux.org/packages/amoxtli-bin) de l'AUR installe
le binaire publié et les complétions du shell :

```bash
yay -S amoxtli-bin
```

Les [versions publiées](https://github.com/bornholm/amoxtli/releases) comprennent
aussi des archives pour Linux, macOS et Windows, et des paquets `.deb` et
`.pkg.tar.zst`.

## Espace de travail

`amoxtli init` crée dans le répertoire courant :

```
.amoxtli/
  config.yaml    # configuration (index, LLM, retrieval, converters)
  .gitignore     # ignore data/ et .env
  data/          # magasin SQLite + index bleve/vectoriel + tâches persistantes
```

Les autres commandes découvrent l'espace de travail en remontant l'arborescence
depuis le répertoire courant (comme `git`). On peut forcer le point de départ
avec `-C <dir>`, pointer une configuration précise avec `--config <fichier>`, ou
désigner directement un répertoire `.amoxtli/` via la variable d'environnement
`AMOXTLI_DIR` (utile pour `amoxtli mcp`, dont le répertoire de travail est
imposé par le client MCP).

## Configuration

`config.yaml` interpole les variables d'environnement : `${VAR}` échoue si la
variable est absente, `${VAR:-défaut}` fournit une valeur de repli, `$$` insère
un `$` littéral. Les secrets peuvent aussi être placés dans un fichier
`.amoxtli/.env` (`CLE=valeur`, ignoré par git) chargé avant l'environnement du
processus.

L'index plein-texte (bleve) est actif par défaut. L'index vectoriel
(sqlite-vec) est activé automatiquement (`enabled: auto`) dès qu'un modèle
d'embeddings est configuré sous `llm.embeddings`. Les fonctions pilotées par LLM
(`reranking`, `grounding_check`, `iterative`, `decomposition`, recherche
`--deep`) exigent une section `llm.chat`. Fournisseurs supportés : `openai`,
`openrouter` et `mistral`. Le fournisseur `openai` couvre en outre tout endpoint
compatible OpenAI (Ollama, vLLM…) via `base_url`.

### Profils de récupération

`retrieval.profile` choisit un préréglage des étages LLM, du moins cher au plus
poussé — les clés explicites (`reranking`, `grounding_check`, …) s'ajoutent
par-dessus :

| Profil | Étages | Appels chat / recherche |
|---|---|---|
| `fast` | embeddings + fusion RRF + dédup | 0 |
| `balanced` | + HyDE (seedé, mis en cache) | 1 (0 si requête répétée) |
| `precision` | + évaluateur de grounding | 2 |
| *(vide)* | défaut historique : HyDE + Judge | 2 |

`fast` fonctionne sans `llm.chat` ; `balanced` et `precision` l'exigent.

### Reranking sans modèle

`retrieval.lexical_reranking` réordonne les résultats fusionnés à partir de la
seule requête et du texte déjà récupéré : BM25 dont l'IDF est calculé **sur le
pool de candidats**, mélangé au score fusionné. Aucun appel chat, aucun token,
quelques millisecondes.

Il existe parce que la fusion RRF est volontairement aveugle à la magnitude des
scores : un candidat sorti au rang 1 par la branche vectorielle y pèse autant
qu'une correspondance lexicale parfaite au rang 1. Rescorer sur le contenu remet
les deux branches sur une échelle unique.

| Jeu | nDCG@10 sans | avec | Δ |
|---|---|---|---|
| BEIR SciFact (EN) | 0,635 | 0,780 | +23 % |
| PIAF (FR) | 0,733 | 0,777 | +6 % |
| BEIR nfcorpus (EN, médical) | 0,318 | 0,328 | +3 % |

Aucune régression sur les trois, le gain se concentrant en tête de classement.
Il est donc **activé par défaut dans tous les profils** : aucune configuration
n'existe dans laquelle il soit l'option coûteuse. `lexical_reranking: false`
l'éteint.

Une conséquence à connaître : il réécrit les scores en `1/(1+rang)` et modifie
donc l'ordre *et* l'échelle des scores retournés. Si vous dépendez des scores
bruts de la fusion, ou de curseurs de pagination émis avant cette version,
désactivez-le explicitement.

Mutuellement exclusif avec `reranking` (la variante LLM) : le pipeline n'a qu'un
emplacement de reranker.

Le grounding (`grounding_check`, ou le profil `precision`) applique son verdict
selon `retrieval.grounding_mode` : **`demote` (défaut)** garde tous les
documents mais relègue les non pertinents en fin de liste — il préserve le
rappel *et* améliore le classement ; **`filter`** supprime les documents non
pertinents — forte précision de liste mais rappel tronqué, pour du RAG à listes
courtes. Sur SciFact (corpus complet, 300 requêtes, mistral-small-24b) : demote
nDCG@10 0,752 / Recall@10 0,867 vs filter 0,618 / 0,649. Attention : avec un
petit modèle chat, `filter` peut effondrer le rappel (sur-filtrage) — une raison
de plus de garder demote.

### Cache LLM

Dès que `llm.embeddings` ou `llm.chat` est configuré, un cache persistant sur
disque (`llm.cache`, activé par défaut, répertoire `cache/` dans `.amoxtli/`)
mémorise les vecteurs d'embeddings (`cache/embeddings`) et les complétions de
chat déterministes — HyDE est seedé par requête (`cache/chat`) —, clés par
modèle : réindexer un contenu inchangé ou répéter une requête identique ne
touche plus les endpoints (ni leur facturation, ni leur rate-limit). Les
clients par étage (`llm.stages`) bénéficient du même cache de chat. `amoxtli
cache purge` vide le cache ; les statistiques hits/misses sont journalisées en
mode `--verbose`.

Le cache est nettoyé au plus une fois par jour, à la fin d'une commande :
les entrées inutilisées depuis `llm.cache.max_age` (durée Go, défaut `2160h`
soit 90 jours, `0s` pour désactiver) sont supprimées, puis les moins
récemment utilisées jusqu'à tenir dans `llm.cache.max_size` octets (défaut
`0`, sans limite). Lire une entrée compte comme une utilisation. `amoxtli cache
prune [--max-age <durée>] [--max-size <octets>]` lance ce nettoyage tout de
suite.

### Cache de compilation SQLite

SQLite est embarqué en WASM et compilé en code natif à l'ouverture, ce qui
prend de 0,5 à plus d'une seconde selon la machine. Le résultat est conservé
dans le répertoire de cache de l'utilisateur (`~/.cache/amoxtli/wasm` sous
Linux, `$XDG_CACHE_HOME` respecté) et partagé par tous les espaces de travail : seule la première
commande paie la compilation. Le répertoire peut être supprimé à tout moment.
Une mise à jour d'amoxtli qui change la version de SQLite ou de wazero y ajoute
une entrée d'environ 8 Mo sans retirer la précédente : le supprimer de temps en
temps récupère cette place.
S'il est corrompu il est reconstruit, et s'il n'est pas utilisable la CLI
compile SQLite à chaque démarrage. Il n'est pas placé dans `.amoxtli/` parce
qu'il contient du code exécuté tel quel, qui ne doit pas pouvoir arriver avec
un dépôt cloné.

### Convertisseurs de fichiers

Sans convertisseur, seul le `.md` est indexable. La section `converter` en
active quatre, tous routés par extension :

| Convertisseur | Formats | Activation |
|---|---|---|
| `pandoc` | `.docx .rtf .odt .md .rst .epub .html .tex .txt` | `auto` = binaire `pandoc` présent |
| `libreoffice` | pandoc **+ `.doc`** | `auto` = binaires `libreoffice` **et** `pandoc` présents ; remplace le pandoc autonome |
| `native` | `.xlsx .xlsm .ods .xls .doc .txt` | `auto` = toujours, aucun binaire requis ; laisse `.doc` et `.txt` aux deux précédents quand ils sont actifs |
| `genai` | extensions configurées (OCR/LLM : PDF, images…) | opt-in explicite : `enabled: true` + `dsn` + `extensions` |

Le convertisseur `genai` utilise un DSN d'extraction distinct du client chat :
`mistral://?apiKey=${MISTRAL_API_KEY}` ou `marker://host:port`. Ses extensions
sont prioritaires sur les autres convertisseurs en cas de recouvrement.

`converter.native.enabled: false` laisse les tableurs hors de l'index. Voir
[converters.md](converters.md) pour ce que le convertisseur natif lit.

### Images

La section `converter.vision` décrit les images avec un LLM vision pour les
rendre cherchables. Elle est opt-in et exige un client chat capable de vision
(dédié, ou `llm.chat` à défaut) :

```yaml
converter:
  vision:
    enabled: true
    chat:                                     # absent : réutilise llm.chat
      provider: openrouter
      model: qwen/qwen2.5-vl-72b-instruct
      api_key: ${OPENROUTER_API_KEY}
    extensions: [.png, .jpg, .jpeg, .webp, .gif]
    max_image_size: 10485760                  # 0 = défaut (10 Mio), au-delà : image réduite
    max_source_size: 67108864                 # 0 = défaut (64 Mio), au-delà : image refusée
    # prompt: |                               # remplace le prompt par défaut
    #   ...
    embedded:
      enabled: true                           # images embarquées dans les documents
      min_dimensions: 64                      # 0 = défaut (64), négatif = pas de filtre
      max_images_per_document: 32             # 0 = défaut (32)
      concurrency: 2                          # 0 = défaut (2)
```

Un fichier image devient un document markdown portant la métadonnée
`type=image` ; les images embarquées dans un document voient leur description
insérée en texte à côté d'elles.

```bash
amoxtli add ./captures/*.png
amoxtli search "tableau de bord des ventes" --filter type=image
```

Les extensions de `converter.vision` sont routées **avant** celles de
`converter.genai`. `embedded.enabled` exige `vision.enabled`, et active au
passage l'extraction des médias par pandoc (sinon les images des `.docx`/`.odt`
sont perdues). Les descriptions sont mises en cache par contenu d'image sous
`<llm.cache.path>/vision/` : une réindexation ne rappelle pas le modèle.

Pour rendre les images **réaffichables** (et pas seulement cherchables), la
section `images` active un stockage adressé par contenu ; les documents y
renvoient via `amoxtli://images/<hash>`, une destination qui survit au rendu des
extraits, et le serveur MCP expose alors l'outil `fetch_image` :

```yaml
images:
  # auto (défaut) : "database" si store.driver est postgres, "fs" sinon ;
  # "none" désactive. Avec auto, le stockage suit converter.vision.enabled ;
  # nommer un backend explicitement l'active à lui seul.
  store: auto
  path: blobs        # backend fs, relatif au répertoire .amoxtli
  max_size: 0        # 0 = défaut (10 Mio)
```

Deux commandes lisent ce stockage :

```bash
amoxtli image list                                   # hash, type média, taille, total
amoxtli image get <hash> -o schema.png               # par hash nu…
amoxtli image get amoxtli://images/<hash> -o s.png   # …ou par l'URI vue dans une section
amoxtli image get <hash> > schema.png                # redirection et pipes fonctionnent
```

`image get` suit la convention de `curl` : il **refuse d'écrire du binaire dans
un terminal**. Rediriger, piper ou passer `-o <fichier>` fonctionne ; `-o -`
force la sortie standard quoi qu'il arrive. Le message de confirmation de `-o
<fichier>` part sur stderr, pour que la sortie standard reste exacte à l'octet.

`amoxtli cleanup` ramasse au passage les blobs qu'aucun document ne référence
plus, et `amoxtli backup` les inclut dans le snapshot.

Guide complet — coûts, choix du modèle, garde-fous de sécurité, réaffichage :
[docs/images.md](images.md).

### Code source

L'indexation de code source est active par défaut (`indexing.code.enabled:
auto`, tree-sitter en pur Go, aucun outil externe). Les fichiers `.go`, `.js
.mjs .cjs .jsx`, `.ts .mts .cts`, `.tsx`, `.py .pyi` et `.php` sont découpés en
sections au niveau des déclarations (fonctions, méthodes, types/classes, avec
leurs commentaires de documentation) et reçoivent automatiquement les
métadonnées `type=code` et `language=<nom>`, filtrables à la recherche :

```bash
amoxtli add -c code $(git ls-files '*.go')     # indexer le code d'un dépôt
amoxtli search "parse configuration" --filter language=go   # code Go seul
amoxtli search "parse configuration" --filter '!type'       # documentation seule
```

La table `indexing.code.extensions` étend ou remplace le routage
extension→langage (ex. `.phtml: php`). Langages intégrés : `go`, `javascript`,
`typescript`, `tsx`, `python`, `php`.

## Commandes

| Commande | Rôle |
|----------|------|
| `init [--force]` | Initialise l'espace de travail |
| `add <fichier>... [-c collection] [--meta k=v] [--base-dir d] [--no-wait] [--no-ignore] [--no-file-metadata] [--timeout d]` | Indexe des fichiers |
| `sync <dir> [-c collection] [--filter glob] [--base-dir d] [--dry-run] [--no-wait] [--no-ignore] [--no-file-metadata] [--timeout d]` | Synchronise l'index avec une arborescence (indexe, ignore l'inchangé, supprime les disparus) |
| `search <requête> [-n N] [-c coll] [--filter k=v] [--cursor c] [--deep] [--facts] [--no-content]` | Recherche (—`--deep` = itérative LLM) |
| `doc list\|show\|delete` | Inspecte et supprime des documents (liste par métadonnées avec `list --filter`, suppression par lot via filtres) |
| `facts suggest\|query\|entities\|schema\|rebuild` | Interroge les [faits](#faits) extraits des documents |
| `collection create\|list\|show\|rename\|describe\|stats\|delete` | Gère les collections |
| `image list\|get` | Liste les images stockées et en extrait une |
| `task list\|show\|cancel` | Suit les tâches d'indexation |
| `reindex [-c coll]` / `cleanup [-c coll]` | Maintenance de l'index |
| `cache purge` | Vide le cache LLM sur disque (embeddings + chat) |
| `cache prune [--max-age d] [--max-size n]` | Supprime les entrées du cache LLM inutilisées ou en excès de taille |
| `backup [-o fichier]` / `restore <fichier>` | Sauvegarde/restauration ; l'index plein texte n'est pas dans la sauvegarde, `restore` le refait à partir des documents |
| `mcp` | Serveur MCP sur stdio |

Options globales : `--json` (sortie machine), `-C <dir>`, `--config <fichier>`,
`-v/--verbose` (journalisation debug sur stderr).

Les filtres de métadonnées de `search --filter` et de `doc list --filter`
acceptent les opérateurs `=`, `!=`, `>`, `>=`, `<`, `<=` (ex.
`--filter 'year>=2020'`), plus deux formes de présence : `clé?` (le document
porte la clé) et `!clé` (il ne la porte pas). Les valeurs sont typées
automatiquement (`true`/`false` en booléen, nombre, sinon chaîne). Les
guillemets sont nécessaires avec `<`, `>`, `!` et `?`, que le shell interprète
sinon.

Un `--cursor` est lié au `--filter` avec lequel il a été émis : le rejouer sous
un filtre différent est refusé (il désignerait une position dans un autre
classement, d'où doublons et trous). Reprendre sans `--cursor` repart de la
première page. Un filtre équivalent mais écrit autrement (conditions
réordonnées, `2020` au lieu de `2020.0`) reste accepté.

⚠️ Tous les opérateurs **exigent que la clé soit présente**, `!=` compris :
`--filter 'type!=code'` ne remonte pas les documents dépourvus de `type`. C'est
la sémantique « SQL NULL-like » (voir
[docs/architecture.md](architecture.md#sémantique-du-filtre)) ; pour cibler
l'absence, utiliser `--filter '!type'`. Les clés sont limitées à
`[A-Za-z0-9_-]` (128 caractères max) ; une clé hors de ce jeu est rejetée.

### Faits

Avec une ontologie, l'indexation extrait aussi les faits que les documents
énoncent. Le fichier, relatif au dossier `.amoxtli`, déclare les types, les
relations et les règles d'extraction (voir
[docs/ontology.md](ontology.md#configuration-yaml)) :

```yaml
ontology:
  path: ontology.yaml
```

```bash
amoxtli facts suggest -o .amoxtli/ontology.yaml   # ébauche tirée des documents indexés
amoxtli facts rebuild       # après avoir ajouté ou modifié l'ontologie
amoxtli facts schema        # types et relations
amoxtli facts entities --type Projet --search sheila
amoxtli facts query 'MATCH (p:Projet)-[:client]->({name: "Acme"}) RETURN p'
amoxtli facts query 'MATCH (p)-[r:responsable]->(qui) WHERE at(r, "2019") RETURN p, qui'
```

Pour commencer sans rien écrire, `extends: [documents, code]` suffit comme
contenu du fichier : il donne les faits sur les
[documents](ontology.md#le-modèle-des-documents) et sur le
[code Go](ontology.md#le-modèle-du-code), si `indexing.code` est actif, comme
c'est le cas par défaut. Le module d'un fichier est lu dans le
`go.mod` au-dessus de lui. Avec `--base-dir`, il n'est trouvé que si ce dossier
est la racine de l'espace de travail.

```bash
amoxtli facts query 'MATCH (f)-[:declares]->(s {short_name: "Open"}) RETURN f, s'
amoxtli facts query 'MATCH (a)-[:calls]->({name: "example.net/app/store.Open"}) RETURN a'
```

`facts suggest` propose une ontologie à relire et à renommer, d'après ce que les
documents ont en commun (voir
[docs/ontology.md](ontology.md#une-ébauche-tirée-du-corpus)). Elle n'écrase jamais
un fichier existant.

`facts rebuild` relit les documents déjà indexés et liste les valeurs qui n'ont
donné aucun fait : c'est le moyen de mettre au point une règle. `query` et
`entities` acceptent `-c/--collection` et `--filter`, qui restreignent les
documents dont les faits sont lus.

`search --facts` affiche avant les résultats les faits sur les entités que la
requête nomme, au plus 10 par entité (voir
[docs/ontology.md](ontology.md#avec-une-recherche)). Côté MCP, c'est le paramètre
`facts` de `search` : les faits y occupent au plus la moitié de
`mcp.max_content_chars`, `total` indique s'il en reste, et
`omitted_entities` combien d'entités n'ont pas tenu dans la réponse.

### Métadonnées de fichier

`add` et `sync` attachent par défaut à chaque document les attributs du fichier
indexé, directement utilisables comme clés de `--filter` :

| Clé | Valeur | Exemple de filtre |
|-----|--------|-------------------|
| `filename` | Nom du fichier, extension comprise | `--filter filename=cli.md` |
| `extension` | Extension en minuscules, sans le point | `--filter extension=md` |
| `size` | Taille en octets | `--filter 'size>100000'` |
| `mtime` | Date de dernière modification sur disque | `--filter 'mtime>=2026-01-01T00:00:00Z'` |
| `dirname` | Répertoire du fichier, exprimé comme la source (relatif à `--base-dir` s'il est posé, absolu sinon) | `--filter dirname=/docs` |
| `indexed_at` | Date de passage à l'indexation | `--filter 'indexed_at<2026-01-01T00:00:00Z'` |
| `lang` | Langue naturelle dominante du document, code ISO 639-1 | `--filter lang=fr` |

```bash
amoxtli sync --base-dir . ./docs
amoxtli search "authentification" --filter dirname=/docs/guides --filter extension=md
amoxtli search "authentification" --filter 'indexed_at<2026-01-01T00:00:00Z'   # seulement parmi les documents indexés avant 2026
amoxtli doc list --filter 'indexed_at<2026-01-01T00:00:00Z'                    # tous les documents indexés avant 2026
```

`search` ne rend que les meilleurs résultats d'une question ; `doc list` rend
tous les documents qui répondent au filtre, page par page (`--limit`, `--page`),
avec leur nombre total. Plusieurs `--filter` se cumulent, entre eux et avec
`--collection`, `--orphaned` et `--source-like`.

- Les dates sont stockées au format canonique (RFC 3339, UTC, précision
  nanoseconde) : leur comparaison lexicographique est chronologique, quel que
  soit le backend. Un opérande de filtre écrit en RFC 3339 est canonicalisé de
  la même façon.
- `--meta k=v` l'emporte sur la valeur dérivée de la même clé : c'est la
  soupape quand l'attribut déduit ne convient pas.
- Ces clés s'ajoutent à celles injectées par les analyseurs (`type=code`,
  `language=<nom>`) sans les remplacer.
- `lang` est déduit du contenu, pas du fichier : il est donc posé quelle que
  soit la voie d'ingestion (`add`, `sync`, API Go, MCP) et `--no-file-metadata`
  ne le désactive pas. Ne pas le confondre avec `language`, qui désigne un
  **langage de programmation** pour les documents `type=code`.
- La détection est prudente : si elle n'est pas fiable — document trop court,
  suite de chiffres, code brut — la clé `lang` est simplement **absente**. Une
  valeur fausse exclurait silencieusement le document de tout filtre de langue,
  une clé absente non. Conséquence pratique : `--filter lang=fr` ne remonte
  jamais un document dont la langue n'a pas pu être établie ; utilisez
  `--filter '!lang'` (absence) pour les inventorier.
- `amoxtli collection stats <id>` récapitule les langues présentes et leur
  volume — l'inventaire à consulter avant de conclure qu'une requête « ne
  remonte rien » alors qu'elle interroge un fonds rédigé dans une autre langue.

### Interroger un fonds multilingue (`retrieval.translation`)

Une requête posée dans une autre langue que les documents perd du rappel, mais
**pas sur les deux canaux de la même façon** : mesuré sur SciFact, une question
française sur un corpus anglais coûte **40 %** du nDCG@10 au plein-texte contre
**3 %** au vectoriel (`bge-m3`), un embedder multilingue franchissant déjà la
barrière (voir [performance-overview.md](performance-overview.md)).

```yaml
retrieval:
  translation:
    enabled: true
    max_languages: 2
```

Activée, l'option élargit la requête envoyée à l'index **plein-texte** avec sa
traduction dans les langues du corpus (métadonnée `lang`) ; l'index vectoriel
conserve la formulation d'origine.

- La requête initiale est **conservée** à côté des traductions : pour BM25 la
  concaténation agit comme une disjonction de termes, la transformation ne peut
  donc pas coûter du rappel.
- Un corpus déjà rédigé dans la langue de la question **ne déclenche aucun
  appel** : les langues cibles sont l'inventaire du corpus moins celle de la
  requête, et si le reste est vide la recherche passe sans étape LLM.
- `max_languages` borne le nombre de langues cibles (les plus représentées
  d'abord), *après* exclusion de la langue de la requête. Une longue traîne de
  langues diluerait les statistiques de termes de BM25.
- Le coût est d'un appel chat par requête distincte, mais la complétion est
  déterministe (température 0, seed dérivé de la requête) donc **mise en cache
  sur disque** — contrairement à HyDE dont la valeur tient à sa variété, une
  même question reposée est gratuite.
- `llm.stages.translate` permet de pointer cette étape vers un modèle plus
  petit : traduire une requête courte ne demande pas le modèle de raisonnement
  du reste du pipeline.
- `--no-file-metadata` les désactive ; seul ce qui est passé par `--meta` est
  alors enregistré.
- Elles ne sont posées qu'au moment où le fichier est lu sur le disque : les
  documents déjà présents dans l'index ne les portent pas. Comme `sync` ignore
  les fichiers inchangés (ETag mtime+taille) et que `reindex` reconstruit
  l'index à partir des documents **stockés**, rattraper un fonds existant
  demande de le réingérer depuis le disque — `amoxtli doc delete
  --source-like 'file:///docs/%'` puis `amoxtli sync`, ou un `add` sur les
  fichiers concernés (une source déjà connue est remplacée).

### Supprimer par lot (`doc delete`)

- `--collection`, `--orphaned` et `--source-like` se cumulent : un document doit
  répondre à tous pour être supprimé. Les identifiants et `--source`, eux,
  s'ajoutent à cette sélection.
- `--source-like` cherche son motif n'importe où dans la source. `%` y remplace
  un texte quelconque et `_` un caractère quelconque : `my_docs` sélectionne aussi
  `my-docs`. Avec SQLite, majuscules et minuscules sont confondues ; avec
  PostgreSQL, non.
- `--dry-run` affiche les documents qui seraient supprimés, sans rien supprimer.

### Chemins sources (`--base-dir`)

Par défaut, `add` et `sync` enregistrent chaque document avec le chemin **absolu**
du fichier indexé (`file:///home/alice/projets/kb/docs/cli.md`). Ce chemin
ressort tel quel dans `doc list`, dans les résultats de recherche et dans les
outils MCP `search` / `list_documents` : il révèle la topologie du système de
fichiers de la machine qui indexe.

`--base-dir <dir>` retire ce préfixe et ne conserve que le chemin relatif :

```bash
amoxtli add --base-dir . ./docs/cli.md     # source : file:///docs/cli.md
amoxtli sync --base-dir . ./docs           # idem sur toute l'arborescence
```

- Le chemin stocké garde son `/` initial : il reste une URL `file://` bien
  formée (sans quoi le premier segment serait relu comme un hôte). Ce `/`
  désigne le répertoire de base, pas la racine du système de fichiers.
- Un fichier situé **hors** du répertoire de base est refusé (`… is outside the
  base directory …`) plutôt qu'indexé avec un chemin absolu : aucune fuite ne
  peut passer au travers une fois l'option posée. Pour `sync`, c'est
  l'arborescence passée en argument qui doit se trouver sous `--base-dir`.
- L'option est un drapeau par commande, et non un réglage de `config.yaml` :
  plusieurs racines peuvent cohabiter dans le même index (une invocation par
  racine, chacune avec son propre `--base-dir`).
- Le choix engage la durée : `sync` reconnaît les documents déjà indexés par
  leur source. Passer une arborescence de l'absolu au relatif (ou changer de
  `--base-dir`) la fait réindexer sous ses nouvelles sources ; les anciennes
  entrées restent en place jusqu'à un `amoxtli doc delete --source-like`.
- La sortie des commandes (`sync … : 3 indexed`, statut par fichier) continue
  d'afficher les chemins locaux : elle décrit l'exécution en cours, elle n'est
  pas indexée.

### Ignorer des fichiers (`.amoxtlignore`)

`add` écarte les fichiers correspondant à un fichier `.amoxtlignore`, sur le
modèle de `.gitignore`. Les fichiers écartés apparaissent avec le statut
`ignored` (ce n'est pas une erreur, ils ne comptent pas comme des échecs).

- **Emplacement** : un `.amoxtlignore` par répertoire, appliqués en cascade
  depuis la racine de l'espace de travail (le dossier contenant `.amoxtli`)
  jusqu'au répertoire du fichier considéré.
- **Syntaxe** : façon gitignore — un pattern sans `/` (ex. `*.log`, `build/`)
  s'applique à n'importe quelle profondeur ; un pattern contenant un `/` est
  ancré au répertoire du `.amoxtlignore` ; `#` introduit un commentaire ; `!`
  ré-inclut un fichier.
- **Limitation** : une négation `!` ne peut ré-inclure que dans le même
  `.amoxtlignore` ; elle ne peut pas annuler une règle héritée d'un répertoire
  parent.
- `--no-ignore` indexe les fichiers même s'ils correspondent à une règle.

```gitignore
# .amoxtlignore
*.log
build/
!important.log
```

### Exemple

```bash
amoxtli init
amoxtli add --meta topic=go ./docs/*.md
amoxtli search "modèle de concurrence" -n 3
amoxtli search --deep "comment fonctionne le grounding ?"   # nécessite llm.chat
amoxtli search --facts "quels projets utilisent PostgreSQL ?"  # avec les faits sur les entités citées, nécessite une ontologie
```

## Serveur MCP

Le serveur MCP expose par défaut quatre outils en lecture seule : `search` (contenu des
sections inline, option `filters` — mêmes expressions que `--filter`,
ex. `["type=code", "language=go"]`), `fetch_sections`, `list_collections` et
`list_documents` (même option `filters` : tous les documents qui y répondent, et
pas seulement les meilleurs résultats d'une question).

Les clients bornent la taille d'un résultat d'outil (souvent 16 Kio) et coupent
au-delà, sans égard pour ce qui se trouve à l'endroit de la coupe. Le serveur
répond donc déjà sous cette taille : `mcp.max_content_chars` (10000 caractères
par défaut) borne le contenu total renvoyé inline par `search`. Ce budget est
dépensé en sections entières, les mieux classées d'abord, plutôt que découpé en
parts égales : quinze sections se partageant 10000 caractères reçoivent 666
caractères chacune, soit le début de chaque section et rarement le passage qui a
provoqué la correspondance. Les sections que le budget ne couvre plus reviennent
sans contenu, et toute section non renvoyée en entier porte `total_length` et
`next_offset`, de quoi lire la suite avec `fetch_sections`. `list_documents` renvoie de son côté une page à la fois
(`limit`, 20 par défaut, et `page`), `total` indiquant s'il en reste.

`fetch_sections` renvoie par défaut le contenu complet des sections demandées.
Lorsqu'une section dépasse la limite de taille des résultats d'outil du client,
elle se lit par tranches via `offset` et `length` (comptés en caractères) :
chaque section renvoyée indique sa `total_length` et, s'il reste du contenu, le
`next_offset` auquel reprendre.

`search` et `list_documents` renvoient les métadonnées de chaque document dans
un champ `metadata`. L'agent découvre ainsi les clés et valeurs réellement
indexées, et peut les réinjecter dans `filters` au tour suivant sans les
deviner.

Avec une [ontologie](#faits), deux outils s'ajoutent : `query_facts`, dont la
description donne à l'agent le langage de requête et les relations du schéma, et
`list_entities`. `query_facts` renvoie 50 lignes sans `LIMIT` (500 au plus) et
trois passages par ligne, à lire avec `fetch_sections`.

La profondeur de recherche n'est pas un paramètre d'outil : elle relève de la
configuration de l'espace de travail. Avec `retrieval.iterative.enabled: true`,
chaque appel à `search` emprunte l'orchestration itérative (reformulation pilotée
par le grounding) et remonte le nombre de tours dans `rounds` ; sinon il s'agit
d'une recherche paginée simple. Le verdict `grounding` est joint dès que
l'évaluateur tourne (`retrieval.grounding_check`, `retrieval.iterative` ou
`retrieval.profile: precision`).

Deux transports sont disponibles :

- `amoxtli mcp stdio` (ou simplement `amoxtli mcp`) sert le protocole sur
  stdin/stdout ; **tous les diagnostics vont sur stderr**. C'est le mode
  « un processus par client », lancé par le client MCP lui-même.
- `amoxtli mcp http --addr :8080` sert le transport HTTP streamable depuis un
  **processus unique et durable** qui gère plusieurs sessions client
  concurrentes. C'est la brique d'une utilisation mutualisée (front de chat
  multi-utilisateurs).

Exemple d'entrée dans la configuration d'un client MCP (transport stdio) :

```json
{
  "mcpServers": {
    "amoxtli": {
      "command": "amoxtli",
      "args": ["mcp", "stdio"],
      "env": { "AMOXTLI_DIR": "/chemin/vers/mon-projet/.amoxtli" }
    }
  }
}
```

## Concurrence

Les backends **par fichier** (bleve full-text, sqlite-vec, store sqlite) prennent
un verrou exclusif : **un seul processus amoxtli peut utiliser un tel espace de
travail à la fois**. Un fichier de verrou (`.amoxtli/data/lock`) est pris par
toute commande ouvrant ces index et produit un message clair si l'espace est
déjà occupé (par exemple un `amoxtli mcp` en cours). Pour indexer pendant qu'un
serveur MCP tourne, arrêtez-le d'abord.

Pour un déploiement **mutualisé** (plusieurs processus, ou un serveur
`mcp http` partagé par plusieurs utilisateurs), basculez sur un backend
client-serveur PostgreSQL :

```yaml
store:
  driver: postgres
  dsn: postgres://user:pass@host:5432/kb?sslmode=disable
index:
  driver: postgres   # index hybride full-text + pgvector
```

La base PostgreSQL doit disposer des extensions `vector` et `unaccent` (p. ex.
image Docker `pgvector/pgvector`). Dans ce mode, aucun état exclusif n'est posé
sur le disque : le verrou de workspace est ignoré et **plusieurs instances
`amoxtli mcp http` peuvent servir la même base simultanément**. L'index et le
store peuvent partager le même DSN (`index.postgres.dsn` par défaut = `store.dsn`
lorsque le store est postgres).
