# Convertisseurs de fichiers

Binaires externes requis selon le convertisseur : `pandoc` (`convert/pandoc`), `libreoffice` (`convert/libreoffice`). `convert/genai` utilise une API d'extraction LLM/OCR (Mistral OCR, Marker). `convert/native` n'a besoin de rien.

Le convertisseur se branche via `amoxtli.WithFileConverter(...)` ; l'ingestion route alors automatiquement tout fichier non-markdown à travers lui avant parsing et indexation. `convert.NewRouted(...)` combine plusieurs convertisseurs par extension.

L'ingestion étant asynchrone, `IndexFile` renvoie un `task.ID` : on suit la progression et les messages d'étape (« converting document », « parsing document », « indexing document »…) via `codex.TaskState(ctx, id)`.

Voir [`example/convert`](../example/convert/main.go) (implémente aussi un `convert.Converter` minimal, sans binaire externe).

## Convertisseur natif

`convert/native` lit en Go, sans binaire externe ni fichier temporaire, `.xlsx`, `.xlsm`, `.ods`, `.xls` (Excel 95 à 2003), `.doc` (Word 97 à 2003) et `.txt` (UTF-8 ou Windows-1252). Placez-le **après** `convert/libreoffice` ou `convert/pandoc` dans `convert.NewRouted(...)` : pour les extensions communes (`.doc`, `.txt`), eux gardent les images et la mise en forme.

- **Tableurs.** Le nom du fichier sert de titre, et chaque feuille visible devient une section. Une ligne vide sépare deux tableaux. Un long tableau est coupé tous les 1 500 octets environ et son en-tête est répété, pour qu'un extrait dise ce que sont ses colonnes. Les formules donnent leur dernière valeur enregistrée, sans être recalculées : LibreOffice en ligne de commande (`--convert-to xls`) enregistre parfois `0` à la place d'un texte calculé, et c'est ce `0` qui est indexé. Les nombres suivent le format de leur cellule, et les dates d'Excel s'écrivent en ISO 8601 (`2026-01-31`) ; celles d'un `.ods` restent telles qu'affichées.
- **Taille.** Le texte d'un tableur est limité à 256 Kio et 512 colonnes. Au-delà, le début est indexé, avec la métadonnée `truncated: true` et un avertissement dans les journaux. Un `.doc` ou un `.txt` de plus de 4 Mio de texte est refusé, comme tout fichier de plus de 64 Mio.
- **`.doc`.** Titres, paragraphes, listes, tableaux, notes et zones de texte sont lus.
- **Non lu.** Images, graphiques, commentaires, feuilles masquées, en-têtes et pieds de page, table des matières et texte supprimé en suivi des modifications.
- **Refus.** Un fichier abîmé, vide, trop gros ou protégé par mot de passe donne une erreur `native.ErrUnreadable`.

## Images

`convert/vision` décrit les fichiers image autonomes (`.png`, `.jpg`, `.jpeg`, `.webp`, `.gif`) via un LLM vision et produit un markdown (titre, description, texte visible) porteur d'un frontmatter `type: image`. Il doit être placé **avant** `convert/genai` dans `convert.NewRouted(...)` : une extension image explicitement routée vers un modèle vision prime sur la même extension listée côté OCR.

Les images *embarquées* dans les documents sont traitées en amont du parsing par `markdown/imagetext.Enrich` (option `amoxtli.WithImageEnrichment`), indépendamment du convertisseur qui a produit le markdown. Ce que chaque convertisseur transmet :

| Convertisseur | Images embarquées | Remarque |
|---|---|---|
| markdown natif | oui | chemins relatifs résolus sous le répertoire du fichier indexé, data-URI décodés |
| `convert/pandoc` | oui, sur option | `WithInlineMedia(maxBytes)` ajoute `--extract-media` et réécrit les médias extraits en data-URI ; sans l'option, les médias sont perdus (comportement historique) |
| `convert/libreoffice` | idem pandoc | il délègue la conversion à pandoc |
| `convert/native` | non | le texte seul est lu |
| `convert/genai` (OCR) | dépend du provider | Mistral OCR et Marker renvoient du markdown pouvant contenir des images en data-URI selon la configuration du provider ; aucun traitement spécifique n'est nécessaire côté amoxtli, la phase d'enrichissement les couvre telles quelles. **Non vérifié sur un échantillon réel** : le comportement exact par provider reste à confirmer |
| `convert/vision` | sans objet | le fichier *est* l'image |

L'inlining pandoc est opt-in car il gonfle la source indexée avec du base64 : la CLI ne l'active que lorsque `converter.vision.embedded.enabled` est vrai, c'est-à-dire quand quelque chose en aval lit réellement les images.
