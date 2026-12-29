# Ontologie : entités, relations et faits datés

> **Expérimental.** L'API, le langage de requête et la configuration YAML
> peuvent changer d'une version mineure à l'autre.

Une recherche trouve des passages. Une ontologie répond à des questions qui
croisent, énumèrent ou datent : « quels projets de ce client utilisent
PostgreSQL ? », « à quelle date avons-nous répondu pour la dernière fois à un
marché sur Kubernetes ? ». Les faits sont lus dans les documents à l'indexation,
enregistrés avec eux, puis interrogés. Aucun LLM n'est nécessaire.

Le package `ontology` décrit ce dont parle un corpus et les faits que ses
documents énoncent. Il ne connaît aucun métier : les types et les relations sont
déclarés par l'application, en Go.

```go
schema, err := ontology.NewSchema(
    ontology.Type("Projet"),
    ontology.Type("Personne"),
    ontology.Type("Logiciel"),
    ontology.Type("BaseDeDonnees",
        ontology.SubtypeOf("Logiciel"),
        ontology.WithEntities(ontology.Entity{
            ID: "postgresql", Label: "PostgreSQL", Aliases: []string{"Postgres"},
        }),
    ),
    ontology.Relation("utilise", "Projet", "Logiciel"),
    ontology.Relation("responsable", "Projet", "Personne", ontology.SingleValued()),
    ontology.Attribute("budget", "Projet", ontology.KindNumber),
)
```

## Entités

`Schema.Resolve` donne l'entité désignée par un texte : d'abord selon le
résolveur du type, puis selon ceux de ses sous-types. Un texte inconnu désigne
une nouvelle entité, identifiée par son `Slug` (sans casse, accents latins ni
ponctuation). `Closed()` le refuse à la place.

- `WithEntities` déclare une liste connue, avec ses alias.
- `WithResolver` branche un annuaire, une base ou une API. Son erreur fait
  échouer l'extraction : inventer une entité à la place la dédoublerait.

## Le temps

Un fait porte deux dates, souvent partielles :

- `Valid` : quand il est vrai. Une borne absente est inconnue ; `Ongoing` dit que
  le fait durait encore quand il a été énoncé ;
- `ObservedAt` : quand un document l'énonce. La date d'indexation ne la remplace
  jamais.

Une `Date` garde sa précision : `Year(2014)` est toute l'année 2014. On obtient
donc une certitude plutôt qu'un booléen :

| Fait | Question | Réponse |
|---|---|---|
| énoncé en 2019, sans période | en 2019 ? | `Certain` |
| énoncé en 2019, sans période | en 2015 ? | `Possible` |
| depuis juin 2019, énoncé en 2021 | en 2020 ? | `Certain` |
| depuis juin 2019, énoncé en 2021 | en 2022 ? | `Possible` |
| jusqu'en 2019 | en 2020 ? | `No` |

`Schema.Timeline` ajoute ce que les faits impliquent les uns sur les autres :

- dans une relation `SingleValued`, un nouvel objet met fin au précédent ;
- ailleurs, seule une fin explicite (`Until`) termine un fait. Utiliser Oracle ne
  prouve pas que PostgreSQL est abandonné ;
- les contradictions restent visibles : aucun des deux faits n'est écarté.

Rien n'est réécrit : retirer un document retire aussi ses effets. Le filtre
d'accès d'un utilisateur s'applique **avant** `Timeline`, sinon les dates
trahiraient des documents qu'il ne peut pas lire.

## Extracteurs

Un extracteur implémente `ontology.Extractor`. `ontology.Extract` les exécute sur
un document et rend les faits, avec les anomalies : faits refusés par le schéma
et valeurs illisibles. Rien n'est enregistré, ce qui permet d'essayer un
extracteur sur un corpus.

Rien ne limite un extracteur au markdown : il reçoit le document, ses
métadonnées et son contenu. Celui d'un `docker-compose.yaml`, par exemple :

```go
services := ontology.ExtractorFunc(func(ctx context.Context, schema *ontology.Schema, doc model.Document, emit func(ontology.Fact) error) error {
    if path.Base(doc.Source().Path) != "docker-compose.yaml" {
        return nil // chaque extracteur choisit ses documents
    }
    // … lire doc.Content(), puis pour chaque service :
    return emit(ontology.Fact{Subject: application, Relation: "service", Object: service})
})

codex, err := amoxtli.New(ctx, /* … */ amoxtli.WithOntology(schema, services, rules))
```

Un extracteur ne voit qu'un document à la fois. Ce qui relie deux documents
apparaît à l'interrogation, quand ils nomment la même entité.

La source d'un fait est toujours celle du document lu, quoi qu'en dise
l'extracteur : c'est elle qui permet de supprimer le fait avec son document et
de savoir qui peut le lire.

## Règles d'extraction (`ontology/extract`)

Le package `extract` lit les faits que les documents rendent explicites, sans
modèle ni LLM. Une règle choisit des documents, y trouve un sujet, puis des
valeurs :

```go
rules := extract.Rules{
    {
        Name:    "réalisations",
        Match:   extract.SourceGlob("realisations/**/*.md"),
        Subject: extract.Entity("Projet", extract.First(extract.Metadata("title"), extract.Heading(1))),
        Facts: []extract.FactRule{
            {Relation: "client", Values: extract.Metadata("partenaires")},
            {Relation: "utilise", Values: extract.Split(extract.ListUnder("Technologies utilisées"), ",")},
        },
        ObservedAt: extract.Metadata("date"),
    },
    {
        Name:    "responsables",
        Each:    extract.Rows("Projet", "Responsable"), // une fois par ligne de tableau
        Subject: extract.Entity("Projet", extract.Field("Projet")),
        Facts: []extract.FactRule{{
            Relation: "responsable", Values: extract.Field("Responsable"),
            From: extract.Field("Début"), To: extract.Field("Fin"),
            OngoingTexts: []string{"en cours"},
        }},
        DateLayouts: []string{"02/01/2006"},
    },
}

extraction, err := ontology.Extract(ctx, schema, document, rules)
```

| Rôle | Fourni |
|---|---|
| Choisir les documents (`Match`) | `SourceGlob`, `Where` (filtre de métadonnées) |
| Découper un document (`Each`) | `Rows` (lignes de tableau), `Matches` (expression régulière à groupes nommés) |
| Trouver un texte | `Metadata`, `Heading`, `ListUnder`, `Links`, `Field`, `SourcePath`, `Source`, `Const`, `First`, `Split` |

`Matcher`, `Scope` et `Selector` sont des interfaces : une application ajoute les
siennes. Les règles fournies sont de simples structures, sans fonction : elles
peuvent aussi venir [d'un fichier YAML](#configuration-yaml).

À savoir :

- **Les documents sont lus comme du markdown**, ce que produisent les
  convertisseurs. Du code source ou un autre format balisé donnerait des
  résultats absurdes : écartez-les avec `Match`.
- **Une clé d'en-tête est lue quelle que soit sa casse** : `Metadata("title")` lit
  aussi `Title`, quand `title` manque.
- **Un titre ou une liste en citation est ignoré**, comme un titre placé dans une
  liste : ils n'appartiennent pas au plan du document.
- **Le texte est lu tel qu'affiché**, sans syntaxe markdown. Un texte barré est
  ignoré. Une expression de `Matches` ne franchit pas les limites d'un
  paragraphe et ne voit pas les tableaux.
- **Aucun format de date n'est deviné** en dehors de l'ISO 8601 : 03/04/2024
  n'est pas le même jour partout. Les mois en toutes lettres ne sont lus qu'en
  anglais (`January 2006`), comme le fait le package `time`.
- **Une fin illisible est signalée et reste inconnue** ; elle ne rend pas le fait
  « en cours ».
- **Une règle incohérente avec le schéma** fait échouer l'extraction dès le
  premier document. `Rules.Validate` la détecte au démarrage.

## Partir d'un modèle existant

Trois points de départ évitent la page blanche. Aucun n'utilise de LLM.

### Le modèle des documents

Le package `ontology/documents` décrit les documents eux-mêmes et convient à tout
corpus :

| Relation | Lue dans |
|---|---|
| `(Document)-[:title]->` texte | en-tête `title` ou `titre`, sinon le titre de niveau 1 |
| `(Document)-[:author]->(Person)` | en-tête `author`, `authors`, `auteur`, `auteurs` |
| `(Document)-[:topic]->(Topic)` | en-tête `tags`, `keywords`, `categories`, `category`, `topics` |
| `(Document)-[:date]->` date | en-tête `date` |
| `(Document)-[:cites]->(Document)` | liens vers d'autres documents du même site ou dossier |

```go
schema, err := ontology.NewSchema(append(documents.Declarations(), mesDeclarations...)...)
codex, err := amoxtli.New(ctx, /* … */ amoxtli.WithOntology(schema, documents.Rules(), mesRegles))
```

En YAML, `extends: documents` en tête du fichier, ou une liste pour réunir
plusieurs modèles. Les déclarations du fichier s'y ajoutent, sans pouvoir
reprendre les mêmes noms.

```cypher
MATCH (d:Document)-[:topic]->({name: "Kubernetes"}) WHERE d.date > "2023" RETURN d.title, d.date
MATCH (d:Document)-[:cites]->(:Document {title: "Architecture"}) RETURN d.title
```

Un document est identifié par son URL, car plusieurs peuvent porter le même
titre : cherchez-le par `title`, pas par `name`. Ce modèle ne sait rien du métier :
il ne dira pas quels projets sont ceux d'un client.

### Le modèle du code

Le package `ontology/code` décrit le code source, à condition qu'il soit
[indexé comme tel](source-code.md) :

| Relation | Sens |
|---|---|
| `(File)-[:in_module]->(Module)`, `(File)-[:in_package]->(Package)` | où se trouve le fichier |
| `(File)-[:imports]->(Package)` | un import |
| `(File)-[:declares]->(Symbol)` | une fonction, une méthode, un type, une variable ou une constante |
| `(Symbol)-[:member_of]->(Symbol)` | le type d'une méthode |
| `(Symbol)-[:calls]->(Symbol)` | un appel |
| `path`, `short_name`, `kind` | attributs : le chemin d'un fichier, le nom court et la nature d'un symbole |

```go
modules := code.GoModules(code.GoModule{Path: "example.net/app", Root: racine}) // l'URL du dossier du go.mod

schema, err := ontology.NewSchema(append(documents.Declarations(), code.Declarations()...)...)
codex, err := amoxtli.New(ctx, /* … */
    amoxtli.WithSourceCode(sourcecode.DefaultRegistry()),
    amoxtli.WithOntology(schema, documents.Rules(), code.Extractor(code.Go(modules))))
```

En YAML avec la CLI : `extends: [documents, code]`.

```cypher
// Où est déclaré Open ?
MATCH (f)-[:declares]->(s {short_name: "Open"}) RETURN f, s
// Qui appelle les fonctions qui appellent store.Open ?
MATCH (a)-[:calls]->(b)-[:calls]->({name: "example.net/app/store.Open"}) RETURN a, b
// Les méthodes d'un type
MATCH (m)-[:member_of]->({name: "example.net/app/store.Store"}) RETURN m.short_name
```

À savoir :

- **Un symbole porte son nom complet**, casse comprise :
  `example.net/app/store.Store.Close`. Le nom court n'est pas unique :
  cherchez-le par `short_name`.
- **Seul Go est lu pour l'instant.** Un autre langage s'ajoute en implémentant
  `code.Language`.
- **Le module n'est pas écrit dans les fichiers Go** : l'application le donne, la
  CLI le lit dans `go.mod`. Sans lui, un paquet porte le nom de son dossier et
  n'est pas relié aux fichiers qui l'importent.
- **Rien n'est compilé.** Un appel de méthode n'est relevé que si le fichier dit le
  type de la valeur : paramètre, variable créée avec un type explicite, champ
  d'une structure du même fichier. Sur trois projets comparés au compilateur,
  cela donne de 81 à 86 % des appels. Les autres manquent : une réponse vide ne
  prouve pas qu'une fonction est inutilisée.
- **Un fichier qui contient `import . "paquet"`** ne donne pas ses appels vers les
  autres fichiers de son propre paquet : rien n'y dit d'où vient un nom seul.
- **Une conversion vers un type d'un autre fichier** (`time.Duration(n)`) compte
  comme un appel. Ajoutez `kind: "function"` pour l'écarter, quand le symbole est
  dans le corpus.
- **Un paquet au nom courant** (`errors`, `sort`, `time`) est reconnu dans une
  question posée avec [`WithSearchFacts`](#avec-une-recherche), même quand elle
  parle d'autre chose.
- **Le volume est important** : environ 70 faits par fichier, dont 30 appels.

### Une ébauche tirée du corpus

`amoxtli facts suggest` (`Codex.SuggestOntology` en Go) relève ce que les documents
indexés ont en commun et en fait une ontologie à relire :

| Structure | Devient |
|---|---|
| Dossier dont les documents ont des clés d'en-tête communes | un type, nommé d'après le dossier |
| Clé d'en-tête | une relation si ses valeurs se répètent, sinon un attribut |
| Liste sous un même titre dans plusieurs documents | une relation |
| Tableaux de mêmes colonnes, dès 5 lignes | une règle, dont la première colonne est le sujet |

L'ébauche est utilisable telle quelle, mais elle ne connaît que la structure, pas
le sens. Renommez les types et les relations (`project_partner` → `client`),
retirez ce qui ne sert pas, déclarez les alias. Un commentaire indique l'origine
de chaque élément et la liste de ce qui a été écarté. Deux colonnes de même nom
donnent une seule relation, même quand leur sens diffère.

## Indexer les faits

```go
codex, err := amoxtli.New(ctx,
    amoxtli.WithStore(store),
    amoxtli.WithIndex(idx),
    amoxtli.WithOntology(schema, rules),
)
```

Les faits suivent ensuite leur document :

- **à l'indexation**, ils sont extraits avant l'enregistrement du document, puis
  enregistrés avec lui dans la même transaction. Si l'extraction (annuaire
  injoignable) ou l'enregistrement échoue, l'indexation échoue et la version
  précédente reste en place, avec ses faits ;
- **à la suppression**, au remplacement ou au changement des métadonnées du
  document, ils sont supprimés ou relus ;
- **à la restauration** d'une sauvegarde, ils sont extraits de nouveau : la
  sauvegarde n'en contient pas.

Après un changement de l'ontologie, `Codex.RebuildFacts` relit les documents
déjà enregistrés, sans relire les fichiers ni toucher à l'index. Son rapport
liste les valeurs qui n'ont donné aucun fait. Il ne dit rien d'une règle qui n'a
trouvé ni la ligne de tableau ni la phrase cherchées : la plupart des documents
n'en contiennent pas. Tant qu'il n'a pas été appelé, les
anciens faits restent.

Les faits sont stockés dans les tables `document_facts` et `fact_entities` du
store `ingest/gorm` (SQLite ou PostgreSQL). Les noms des entités n'y figurent
qu'une fois par document, quel que soit le nombre de faits qui les citent. **Ils y sont en clair**, pour être sélectionnés en SQL :
un store chiffré refuse donc une ontologie, sauf avec `gorm.WithClearFacts()`. Un
autre store doit implémenter `ontology.Store`.

## Interroger

Le langage est un sous-ensemble en lecture seule d'openCypher :

```go
q, err := query.Parse(`
    MATCH (p:Projet)-[:client]->(:Organisation {name: "Acme"}),
          (p)-[:utilise]->(:Logiciel {name: "PostgreSQL"})
    RETURN p`)

result, err := codex.QueryFacts(ctx, q, amoxtli.FactOptions{})
```

`query.Query` est une structure ordinaire : une application peut la construire
sans passer par le texte.

```cypher
// La dernière réponse à un marché sur Kubernetes
MATCH (:Organisation {name: "Acme"})-[r:repond]->(m)-[:porte_sur]->({name: "Kubernetes"})
RETURN m, r.observed ORDER BY r.observed DESC LIMIT 1

// Les projets d'Ada depuis son arrivée chez Acme
MATCH (a {name: "Ada"})-[e:employeur]->({name: "Acme"}), (a)-[t:participe]->(p)
WHERE since(t, e)
RETURN p

// Qui était responsable en 2019 ?
MATCH (p:Projet)-[r:responsable]->(qui) WHERE at(r, "2019") RETURN p, qui
```

| Élément | Sens |
|---|---|
| `{name: "…"}` | L'entité, par son nom ou un alias, sans tenir compte de la casse ni des accents. `{id: "…"}` pour l'identifiant exact |
| `p.budget`, `p.client` | L'objet d'une relation partant de `p` |
| `r.from`, `r.to`, `r.observed`, `type(r)` | La période du fait, la date du document, le nom de la relation |
| `=` `<>` `<` `<=` `>` `>=` `CONTAINS` | Comparaison d'un champ et d'une valeur. `date()` est aujourd'hui |
| `at(r, "2024-05")` | Le fait est vrai à cette date |
| `during(r, "2019", null)` | Il est vrai à un moment de la période, `null` la laissant ouverte |
| `overlaps(r, s)` | Les deux faits sont vrais en même temps |
| `since(r, s)` | `r` est encore vrai après le début de `s` |

Chaque ligne du résultat porte :

- sa **certitude**, `Certain` ou `Possible`. Une ligne possible n'est ni prouvée
  ni exclue par les dates connues ; les lignes certaines viennent en premier, à
  moins d'un `ORDER BY` ;
- ses **preuves** : les documents et les sections qui énoncent les faits.

`Codex.Entities` liste les entités connues, pour trouver le nom à écrire.

### Avec une recherche

`WithSearchFacts` joint aux résultats d'une recherche les faits sur les entités
que la question nomme :

```go
page, err := codex.SearchPage(ctx, "Quels projets d'Acme utilisent PostgreSQL ?",
    amoxtli.WithSearchFacts(10)) // au plus 10 faits par entité, 0 pour tous

for _, about := range page.Facts {
    fmt.Println(about.Entity, about.Total)
}
```

Les résultats et leur ordre ne changent pas. Les faits qui mènent à plusieurs
entités de la question viennent en premier : ici, les projets d'Acme qui
utilisent PostgreSQL. Viennent ensuite les plus récents. `SearchIterative` accepte
la même option ; `Search`, qui ne renvoie que des résultats, l'ignore. Une page
suivante (`WithSearchCursor`) ne les répète pas.

La reconnaissance n'utilise pas de LLM (`ontology.About`) :

- un nom ou un alias est reconnu sans tenir compte de la casse, des accents ni de
  la ponctuation, et le nom le plus long l'emporte ;
- un pluriel, une faute de frappe ou un synonyme non déclaré ne l'est pas ;
- un nom fait de mots courants (« IT », « OR ») doit être écrit exactement comme
  l'entité, majuscules comprises. Un nombre seul ne désigne rien ;
- les résolveurs sont interrogés pour chaque groupe de mots de la question, sauf
  ceux qui ne sont faits que de mots courants en minuscules : un résolveur
  distant devrait garder ses réponses en mémoire. Son échec fait échouer la
  recherche ;
- seuls les 100 premiers mots de la question sont lus.

La question elle-même n'est pas comprise : « qui n'utilise pas PostgreSQL ? »
donne les faits sur PostgreSQL. Pour une réponse exacte et complète, écrivez une
requête.

### Droits d'accès

`FactOptions.Filter` et `FactOptions.Collections` restreignent les documents lus.
`WithSearchFacts` reprend ceux de la recherche. Ils s'appliquent avant tout calcul : un document interdit n'apparaît ni dans les
lignes, ni à travers la date de fin qu'il donnerait à un autre fait. Comme pour
la recherche, c'est à l'application de fournir le filtre de l'utilisateur.

### Limites

- `OR`, `NOT`, `OPTIONAL MATCH`, les agrégats (`count`) et les chemins de longueur
  variable ne sont pas pris en charge. La requête est refusée, avec l'endroit de
  l'erreur.
- Une réponse vide dit seulement qu'aucun document n'énonce le fait sous une
  forme que les règles savent lire.
- Les jointures se font en mémoire. Une requête qui nomme une entité ne lit que
  les faits qui la concernent ; une requête qui n'en nomme aucune, comme
  `Codex.Entities`, lit tous ceux de la relation : 0,4 ms contre 1,4 s sur
  100 000 faits. Au-delà de 100 000 combinaisons, elle est refusée.

## Configuration YAML

Le package `ontology/yamlconfig` construit le schéma et les règles depuis un
fichier. C'est ce qu'utilise la CLI ([docs/cli.md](cli.md#faits)). Il n'ajoute
rien à l'API Go, et ne couvre pas les résolveurs ou sélecteurs écrits par une
application. Ses extracteurs, elle peut les proposer dans `extends` :

```go
config, err := yamlconfig.Parse(file, yamlconfig.WithModel("compose", declarations, services))
codex, err := amoxtli.New(ctx, /* … */ amoxtli.WithOntology(config.Schema, config.Extractors...))
```

```yaml
types:
  - name: Projet
  - name: Personne
  - name: Logiciel
  - name: BaseDeDonnees
    subtype_of: Logiciel
    closed: false
    entities:
      - {id: postgresql, label: PostgreSQL, aliases: [Postgres]}

relations:
  - {name: utilise, from: Projet, to: Logiciel}
  - {name: responsable, from: Projet, to: Personne, single_valued: true}

attributes:
  - {name: budget, from: Projet, kind: number} # text, number, bool ou date

rules:
  - name: réalisations
    match:
      source: "realisations/**/*.md"
      where: ["!type"] # mêmes filtres que « search --filter »
    subject:
      type: Projet
      value: {first: [{metadata: title}, {heading: 1}]}
    observed_at: {metadata: date}
    facts:
      - relation: utilise
        values: {list_under: [Technologies utilisées], split: [","]}

  - name: responsables
    each: {rows: [Projet, Responsable]} # ou {matches: "… (?P<nom>…) …"}
    subject: {type: Projet, value: {field: Projet}}
    date_layouts: ["02/01/2006"]
    facts:
      - relation: responsable
        values: {field: Responsable}
        from: {field: Début}
        to: {field: Fin}
        ongoing_texts: [en cours]
```

Un sélecteur est l'un de `metadata`, `heading`, `list_under`, `field`,
`source_path`, `source: true`, `links: true`, `const` ou `first`, avec un `split`
facultatif. Une clé inconnue
est refusée.
