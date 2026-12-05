# Manuel d'utilisation détaillé de lynet

> Version v1.0.34 · Pour le client/serveur Go et le client Android
>
> Langue : [简体中文](MANUAL.md) · [English](MANUAL_EN.md) · [Русский](MANUAL_RU.md) · [日本語](MANUAL_JA.md) · Français
>
> Pour un aperçu, voir [README_FR.md](README_FR.md) ; pour une comparaison avec les outils similaires, voir [COMPARISON_FR.md](COMPARISON_FR.md) *(si disponible)*.

Ce manuel est une référence pratique complète : installation, mise en réseau, commandes, configuration, interface d'administration et dépannage. Si vous débutez, commencez par le « Démarrage rapide » ; en cas de problème, allez directement au « Dépannage ».

---

## Sommaire

1. [Concepts clés](#1-concepts-clés)
2. [Installation](#2-installation)
3. [Démarrage rapide : connecter deux machines en 3 minutes](#3-démarrage-rapide-connecter-deux-machines-en-3-minutes)
4. [Référence des commandes](#4-référence-des-commandes)
5. [Référence de configuration](#5-référence-de-configuration)
6. [Modes de connexion et relais](#6-modes-de-connexion-et-relais)
7. [Interface d'administration web](#7-interface-dadministration-web)
8. [Guides de scénarios](#8-guides-de-scénarios)
9. [Dépannage](#9-dépannage)
10. [Sécurité et confidentialité](#10-sécurité-et-confidentialité)
11. [Annexe](#11-annexe)

---

## 1. Concepts clés

lynet est un **réseau local virtuel (VPN) priorisant la connexion directe**. Il utilise une interface virtuelle TUN pour placer des machines situées en différents endroits dans un même sous-réseau IP (`10.88.0.0/16`). Les nœuds privilégient les connexions UDP directes et ne recourent aux relais que si celles-ci échouent.

Ces notions rendent la suite — et le dépannage — beaucoup plus claires :

| Notion | Signification |
| --- | --- |
| **Serveur de battement / de coordination** | Gère l'enregistrement des nœuds, l'attribution des IP virtuelles, l'échange d'adresses, les signaux de perçage NAT et la configuration des relais. Par défaut, il ne transporte aucun trafic. |
| **IP virtuelle** | L'adresse `10.88.x.y` attribuée à l'adhésion. Les nœuds s'atteignent par cette adresse, quelle que soit leur position physique. |
| **Connexion directe (P2P)** | Canal UDP chiffré entre deux nœuds ; le trafic ne passe par aucun tiers. |
| **Perçage (NAT traversal)** | Des nœuds derrière des réseaux privés différents envoient des paquets simultanément pour ouvrir un chemin dans leur NAT. Nécessaire sur la plupart des réseaux domestiques/entreprise. |
| **Nœud à IP publique** | Un nœud disposant de sa propre IP publique et d'un port UDP d'écoute fixe (ex. VM cloud). Les autres nœuds l'atteignent directement sans perçage. |
| **Relais** | Si la connexion directe échoue, un autre nœud en ligne (relais client) ou le serveur (relais serveur) transmet des enveloppes chiffrées. Le serveur ne déchiffre jamais. |
| **Chiffrement de bout en bout** | X25519 + HKDF-SHA256 + AES-256-GCM. Même via un relais serveur, celui-ci ne voit pas le clair. |
| **Identité du nœud** | Une paire de clés X25519 persistée dans `identity.json`. Conservez ce fichier lors d'une réinstallation pour garder votre IP virtuelle et votre identité. |

**Schéma des chemins de données** :

```
Nœud A ──UDP direct chiffré── Nœud B          (par défaut, optimal)
Nœud A ──relais client X──── Nœud B          (A/B ne peuvent pas se joindre, X atteint les deux)
Nœud A ──relais serveur─── Nœud B          (NAT symétrique / CGNAT)
```

---

## 2. Installation

### 2.1 Client Windows (Go headless, recommandé)

1. Téléchargez `lynet-client-windows-go-headless.zip` depuis la Release et décompressez-le où vous voulez.
2. Modifiez si besoin la première ligne de `install.bat` :
   ```bat
   set "SERVER=203.0.113.100:7788"
   ```
3. **Clic droit sur `install.bat` → Exécuter en tant qu'administrateur**.

L'installateur effectue automatiquement : récupération du secret réseau → génération de la configuration → création de l'adaptateur Wintun `lynet` (MTU 1400) → attribution d'une IP virtuelle → autorisation de ICMP / UDP 7789 entrant → enregistrement d'une tâche SYSTEM (démarrage + surveillance toutes les 5 minutes).

**Vérification** dans PowerShell en administrateur :

```powershell
lynet status
lynet ip
```

**Désinstallation** : clic droit sur `uninstall.bat` → administrateur. La configuration est conservée par défaut ; nettoyage complet :

```powershell
powershell -ExecutionPolicy Bypass -File uninstall.ps1 -RemoveConfig
```

> Le désinstallateur ne supprime pas l'adaptateur Wintun (pour éviter d'effacer l'interface d'un autre client). Supprimez l'adaptateur `lynet` dans le Gestionnaire de périphériques si nécessaire.

### 2.2 Client Linux (amd64 / arm64)

Téléchargez `lynet-client-linux-amd64.tar.gz` ou `lynet-client-linux-arm64.tar.gz` depuis la Release, décompressez puis :

```bash
cd lynet-client-linux-*
sudo bash install.sh client -s 203.0.113.100:7788
```

Avec un serveur auto-hébergé et `open_join` désactivé, indiquez le secret :

```bash
sudo bash install.sh client -s <ip-du-serveur>:7788 -k <secret-reseau>
```

L'installateur crée l'adaptateur TUN noyau `lynet`, attribue une IP virtuelle, enregistre le service systemd `lynet` (`Restart=always`) et optimise les tampons UDP.

**Vérification** : `lynet status` / `lynet peers` / `lynet ip`

**Désinstallation** : `sudo bash uninstall.sh`

### 2.3 Serveur auto-hébergé (facultatif)

Pour un réseau entièrement privé, sur un hôte Linux avec IP publique :

```bash
cd server/linux
sudo bash install.sh server
```

L'installateur génère un secret aléatoire, écrit `/etc/lynet/server.json`, enregistre le service systemd `lynet-server`, ouvre TCP+UDP 7788 et TCP 19999, et fixe le sous-réseau à `10.88.0.0/16`. Il affiche le secret et l'URL d'administration à la fin.

Port ou secret personnalisés :

```bash
sudo bash install.sh server -p 7788 -k <secret-personnalise>
```

### 2.4 Client Android

Installez `lynet-android-v1.0.34.apk` et saisissez l'adresse du serveur et le secret réseau au premier lancement. L'APK est signé en debug, destiné à une installation interne.

---

## 3. Démarrage rapide : connecter deux machines en 3 minutes

Deux machines (A : Windows, B : Linux), toutes deux avec le serveur public par défaut :

**Étape 1 : installez le client sur les deux** (voir section 2).

**Étape 2 : obtenez l'IP virtuelle de A** :

```powershell
lynet ip
```

Exemple : `10.88.0.5`.

**Étape 3 : listez les nœuds sur A** :

```powershell
lynet peers
```

Vous devez voir B et son IP virtuelle (ex. `10.88.0.6`). La colonne « Direct » à « oui » signifie que le tunnel est établi.

**Étape 4 : communiquez** :

```powershell
ping 10.88.0.6
ssh user@10.88.0.6
```

Désormais A accède à n'importe quel port de B exactement comme sur un même LAN.

> Si un pair affiche toujours « non », allez à la [section 9 Dépannage](#9-dépannage). La plupart des cas viennent du pare-feu ou d'un NAT symétrique ; un relais dans l'interface d'administration suffit.

---

## 4. Référence des commandes

### 4.1 Commandes client

`lynet` sans arguments ouvre le shell interactif ; tapez `help` pour la liste.

| Commande | Rôle |
| --- | --- |
| `lynet start` | Démarrer le nœud en arrière-plan |
| `lynet stop` | Arrêter le nœud |
| `lynet restart` | Redémarrer le nœud |
| `lynet status` | État local : IP virtuelle, connexion au serveur, pairs en ligne, dernière erreur |
| `lynet peers` | Liste des pairs : IP / plateforme / version / direct / RTT / relais |
| `lynet ip` | Afficher uniquement l'IP virtuelle (pour scripts) |
| `lynet init [args]` | Générer un fichier de configuration (habituellement fait par l'installateur) |
| `lynet version` | Afficher la version |
| `lynet run` | Exécuter au premier plan (utilisé par le service) |
| `lynet` | Ouvrir le shell interactif |

Options de `init` :

| Option | Signification |
| --- | --- |
| `-server <host:port>` | Adresse du serveur |
| `-secret <secret>` | Secret réseau |
| `-name <nom>` | Nom du nœud |
| `-mode tun\|proxy` | Mode de fonctionnement |
| `-socks <adresse>` | Adresse d'écoute SOCKS5 en mode proxy |
| `-listen <port>` | Port UDP local (par défaut 7789) |
| `-iface <nom>` | Nom du périphérique TUN |
| `-notray` | Fonctionner sans icône système |
| `-forward <mapping>` | Redirections de port, séparées par des virgules |
| `-config <chemin>` | Chemin de la configuration (option globale) |

**Commandes interactives** : `status`, `peers`, `ip`, `start`, `stop`, `restart`, `version`, `help`, `exit`.

### 4.2 Commandes serveur

| Commande | Rôle |
| --- | --- |
| `lynet-server status` | État du service + pairs en ligne |
| `lynet-server nodes` | Tableau des nœuds (ID / nom / IP / plateforme / version / en ligne) |
| `lynet-server start` | Démarrer (systemd) |
| `lynet-server stop` | Arrêter |
| `lynet-server restart` | Redémarrer |
| `lynet-server logs [lignes]` | Journaux récents (50 par défaut) |
| `lynet-server version` | Afficher la version |
| `lynet-server run [-config chemin]` | Exécuter au premier plan (utilisé par systemd) |

---

## 5. Référence de configuration

### 5.1 Configuration client

Windows : `C:\ProgramData\lynet\lynet.json` ; Linux : `/etc/lynet/lynet.json`. Les clés d'identité sont dans `identity.json` à côté.

| Champ | Défaut | Signification |
| --- | --- | --- |
| `server` | — | Adresse du serveur `host:port` (TCP/UDP même port) |
| `secret` | — | Secret réseau, doit correspondre au serveur |
| `name` | nom d'hôte | Nom du nœud |
| `mode` | `tun` | `tun` (carte virtuelle) ou `proxy` (SOCKS5) |
| `listen` | `7789` | Port UDP local ; 0 = aléatoire |
| `mtu` | `1400` | MTU, identique aux deux extrémités ; ne pas dépasser 1420 sur Ethernet 1500 |
| `fast_mode` | `true` | Chiffre/authentifie uniquement l'en-tête (CPU faible) ; `false` = AES-GCM complet |
| `raw_mode` | `true` | Avec les pairs compatibles, désactive tout chiffrement ; sinon repli sur fast_mode |
| `aggressive_punch` | `true` | Prédiction de port + scan aléatoire + confirmation prflx — nécessaire pour NAT symétrique |
| `blocked_ports` | `[9993]` | Ports interdits via TUN, évite les boucles avec d'autres outils |
| `exclude_networks` | `172.16/12,10.147/16,10.242/16` | Réseaux exclus des candidats de perçage, évite les tunnels imbriqués |
| `lan_networks` | `[]` | Réseaux supplémentaires considérés comme LAN local |
| `forwards` | `[]` | Redirections en mode proxy, ex. `13389=10.88.0.2:3389` |
| `socks` | — | Adresse d'écoute SOCKS5 en mode proxy |
| `token` | auto | Jeton de propriété émis par le serveur — **ne pas modifier manuellement** |
| `migration_seq` / `migration_target` | — | État de migration du serveur, géré automatiquement |

> Exécutez `lynet restart` après modification. `token` et le fichier d'identité sont des identifiants de propriété — conservez-les lors d'une réinstallation pour garder votre IP.

### 5.2 Configuration serveur

Emplacement : `/etc/lynet/server.json`.

| Champ | Défaut | Signification |
| --- | --- | --- |
| `secret` | généré à l'installation | Secret réseau, les clients doivent correspondre |
| `listen` | `:7788` | Adresse d'écoute, TCP + UDP même port |
| `cidr` | `10.88.0.0/16` | Sous-réseau virtuel, ne doit pas chevaucher les réseaux existants |
| `advertise` | auto | Adresse annoncée ; définir l'IP publiquemanuellement derrière NAT |
| `state_path` | `/var/lib/lynet/state.json` | Chemin de persistance de l'état |
| `admin_listen` | `127.0.0.1:19999` | Adresse d'écoute de l'interface web |
| `open_join` | `true` | Autoriser la récupération du secret avec seule l'adresse ; sinon `-k` requis |
| `lease_ttl_hours` | `168` (7 jours) | Durée du bail ; négatif = jamais |

> Exécutez `lynet-server restart` après modification. Pour exposer l'interface publiquement, mettez `admin_listen` à `0.0.0.0:19999` et **définissez d'abord un mot de passe solide**.

---

## 6. Modes de connexion et relais

La colonne « Relais » du tableau des nœuds propose trois choix correspondant à quatre modes :

| Choix | Signification | Usage typique |
| --- | --- | --- |
| **Direct (sans relais)** | Ne jamais relayer ; outrepasse le repli global | Bon réseau, latence minimale |
| **★ Relais serveur / choisir un nœud client** | Toujours utiliser le relais choisi | Choix explicite en cas d'échec direct |
| **Suivre la valeur par défaut** | Obéir à l'interrupteur global « Relais serveur par défaut » | Adaptation automatique |

**Quatre modes de connexion** :

1. **Direct** : le serveur n'échange que les adresses et les signaux. Les deux côtés percent simultanément (prflx + prédiction ±8 + IPv6) ; latence minimale.
2. **Relais client** : un nœud en ligne joignable des deux côtés transmet. Utile quand A↔B et B↔C passent mais pas A↔C. Nœuds **v1.0.18+** requis.
3. **Relais serveur** : le serveur transmet les enveloppes `LYR`/`LYF` sans déchiffrer. Pour NAT symétrique / CGNAT des deux côtés.
4. **Relais serveur par défaut** : repli global si le direct échoue et aucun relais explicite.

**Comportement v1.0.34** : repasser en « Direct (sans relais) » fait rejeter immédiatement les paquets de relais résiduels par le serveur, sans attendre de battement. Chaque modification incrémente `RelayEpoch`, diffusé avec les battements ; les clients effacent leur cache de routes à réception.

**Les nœuds à IP publique n'ont pas besoin de perçage** : le serveur diffuse leur adresse publique avec les battements ; les autres nœuds la traitent comme candidat prioritaire et envoient directement, sans attendre un rendez-vous de perçage.

---

## 7. Interface d'administration web

Après installation d'un serveur auto-hébergé, ouvrez `http://<ip-du-serveur>:19999`. **Créez un compte administrateur à la première ouverture** ; après 15 minutes d'inactivité, réauthentifiez-vous pour les opérations sensibles.

Trois onglets :

### 7.1 Gestion des nœuds

- **Tri** : les 9 colonnes — statut, nom, IP virtuelle, plateforme, version, adresse publique, arrivée, dernière activité, relais — sont cliquables. Cycle : ascendant ▲ → descendant ▼ → désactivé. L'IP virtuelle trie numériquement et la version est prise en compte (`1.0.9 < 1.0.33`).
- **Renommer / changer IP / désactiver / supprimer** : sélectionnez un nœud. La suppression libère immédiatement l'IP ; les clients se mettent à jour en 10 secondes.
- **Libération groupée** : sélectionnez plusieurs nœuds pour rendre leurs IP au pool.
- **Liste déroulante relais** : choisissez le mode pour chaque nœud.
- **Interrupteur global** « Relais serveur par défaut ».
- **Les trois derniers nœuds ajoutés** sont surlignés rouge / vert / bleu.

### 7.2 Journal d'appariement des perçages

Enregistre les chemins, extrémités, tours et résultats des tentatives de perçage pour chaque paire, ainsi que le retour prflx. Première étape pour comprendre « pourquoi ces deux nœuds ne sont pas directs ».

### 7.3 Migration du serveur

Saisissez à nouveau le mot de passe admin, puis indiquez la nouvelle adresse `IP[:port]` (port omis = port d'écoute du serveur). La configuration persiste dans `state.json`. Les clients recevant la migration récupèrent le secret, effacent leur état et s'enregistrent auprès du nouveau serveur. Si l'ancien serveur est injoignable, les clients obtiennent une adresse de secours depuis la page de découverte intégrée.

> L'interface ne voit que les métadonnées et ne peut déchiffrer aucun trafic.

---

## 8. Guides de scénarios

### 8.1 Relier deux bureaux

Installez un client sur une machine de chaque bureau (les IP publiques sont un bonus), connectez-les au même serveur. Ensuite `ping` l'IP virtuelle de l'autre. Un nœud à IP publique devient automatiquement la cible directe préférée.

### 8.2 Accéder à un port sur une machine distante (mode proxy)

Quand TUN n'est pas possible (pas de root, conteneurs), utilisez `proxy` :

```json
{
  "mode": "proxy",
  "socks": "127.0.0.1:1080",
  "forwards": ["13389=10.88.0.2:3389"]
}
```

Le port local `127.0.0.1:13389` redirige alors vers le port 3389 de `10.88.0.2` dans le réseau.

### 8.3 Éviter les boucles avec d'autres VPN

Si ZeroTier / Docker tournent déjà, conservez `blocked_ports: [9993]` et `exclude_networks` par défaut, sinon l'adresse overlay d'un pair peut devenir candidate et créer une boucle « tunnel dans le tunnel ».

### 8.4 Migration du serveur

Dans l'onglet « Migration du serveur », confirmez le mot de passe et saisissez la nouvelle adresse. Tous les clients en ligne basculent automatiquement. Terminez avant de mettre l'ancien serveur hors ligne.

### 8.5 Déploiement massif de clients Windows

Utilisez le paquet `lynet-client-windows-go-headless` : définissez la ligne `SERVER` dans `install.bat`, déployez silencieusement. La tâche SYSTEM fonctionne sans fenêtre et se rétablit en 5 minutes après un crash.

---

## 9. Dépannage

### 9.1 Arbre de décision

```
lynet status affiche-t-il la connexion au serveur ?
├─ Non → vérifier adresse, accessibilité, pare-feu, état du serveur
└─ Oui → lynet peers affiche-t-il « Direct = oui » pour le pair ?
    ├─ Oui mais ping échoue → vérifier pare-feu OS / ICMP / TUN
    └─ Non → les deux pairs sont-ils derrière NAT symétrique / CGNAT ?
        ├─ Oui → choisir « Relais serveur » ou activer le repli global
        └─ Non → consulter le « Journal d'appariement des perçages »
```

### 9.2 Questions fréquentes

**Q : Puis-je l'utiliser sans IP publique / derrière NAT ?**
Oui, c'est l'objectif. Les clients se connectent au serveur et percent jusqu'aux pairs ; aucun port entrant nécessaire.

**Q : Pourquoi `lynet peers` affiche toujours « non » ?**
Deux NAT symétriques (certains 4G/5G, sorties entreprise) ne peuvent pas percer en P2P pur. Choisissez « Relais serveur » pour ce nœud.

**Q : J'ai une IP mais le ping échoue ?**
Vérifiez que le pare-feu autorise ICMP et l'adaptateur `lynet`. L'installateur Windows le fait automatiquement ; un système classé « Réseau public » doit passer en « Privé ».

**Q : Affiche direct mais le ping échoue ?**
Vérifiez le RTT et la colonne « adresse du pair ». « Direct = non + adresse vide » signifie qu'aucun chemin actif n'a jamais été établi (aucune réponse reçue) — typiquement un problème de chemin de retour NAT symétrique ; le relais est fiable.

**Q : Le serveur voit-il mon trafic ?**
Non par défaut. Même avec relais serveur, il ne transmet que des enveloppes chiffrées.

**Q : Que se passe-t-il si le serveur tombe ?**
Les connexions directes établies ne sont pas affectées ; les nœuds se réenregistrent au retour.

**Q : Conflit avec ZeroTier / Tailscale ?**
Non — lynet utilise sa propre carte. seul risque : chevauchement de sous-réseaux ; changez `cidr`.

**Q : « Échec d'analyse de requête » dans les logs ?**
Vérifiez la compatibilité des versions ; les serveurs récents utilisent `default` pour les champs absents des vieux clients.

### 9.3 Collecte de diagnostics

Joignez ceci lors d'un signalement :

```powershell
lynet version
lynet status
lynet peers
```

Log Windows : `C:\ProgramData\lynet\lynet.log` ; Linux : `journalctl -u lynet -n 200 --no-pager`. Serveur : `lynet-server logs 200`.

---

## 10. Sécurité et confidentialité

- **Chiffrement de bout en bout** : X25519 → HKDF-SHA256 → AES-256-GCM. Le relais serveur ne déchiffre jamais.
- **Secret réseau** : `secret` est le identifiant d'adhésion. Le serveur public a `open_join` actif ; toute personne connaissant l'adresse peut récupérer le secret — les nœuds d'un même serveur sont visibles entre eux. Limitez les services sensibles avec le pare-feu.
- **Interface d'administration** : `127.0.0.1:19999` par défaut. Si exposée, mot de passe solide et idéalement reverse proxy HTTPS.
- **Pare-feu** : n'autorisez que ICMP et UDP 7789 nécessaires ; ne classez pas l'adaptateur `lynet` en « Réseau public ».
- **Production** : préférez un serveur auto-hébergé au serveur public.

---

## 11. Annexe

### 11.1 Ports par défaut

| Port | Rôle |
| --- | --- |
| TCP 7788 | Enregistrement / battement / API |
| UDP 7788 | Signaux de perçage / relais serveur |
| UDP 7789 | Plan de données entre nœuds |
| TCP 19999 | Interface web (serveur auto-hébergé) |

### 11.2 Chemins de fichiers

| Élément | Windows | Linux |
| --- | --- | --- |
| Config client | `C:\ProgramData\lynet\lynet.json` | `/etc/lynet/lynet.json` |
| Clés d'identité | `C:\ProgramData\lynet\identity.json` | `/etc/lynet/identity.json` |
| État | `C:\ProgramData\lynet\status.json` | `/var/lib/lynet/status.json` |
| Log | `C:\ProgramData\lynet\lynet.log` | `journalctl -u lynet` |
| Config serveur | — | `/etc/lynet/server.json` |
| État serveur | — | `/var/lib/lynet/state.json` |

### 11.3 Arborescence

```
github_release/
├── README*.md / MANUAL*.md / COMPARISON*.md
├── server/linux/               # serveur auto-hébergé
├── client/linux/               # client Linux
├── client/windows-go-headless/ # client Go Windows headless
├── installers/                 # paquets d'installation
└── source/                     # sources (anonymisées)
```

### 11.4 Liens

- Projet : https://github.com/yztcsn/lynet
- Dernière version : https://github.com/yztcsn/lynet/releases/tag/v1.0.34
- Comparaisons : [COMPARISON.md](COMPARISON.md)

---

**Manuel d'utilisation détaillé de lynet** · v1.0.34 · Projet : yztcsn
