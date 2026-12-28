# Ontologie : entités, relations et faits datés

> **Expérimental.** Seuls le modèle et l'exécution des extracteurs existent pour
> l'instant : les faits ne sont ni stockés ni interrogeables, et `Codex` ne les
> connaît pas encore.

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

La source d'un fait est toujours celle du document lu, quoi qu'en dise
l'extracteur : c'est elle qui permettra de supprimer le fait avec son document et
de savoir qui peut le lire.
