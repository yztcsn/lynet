# lynet — Réseau local virtuel · Interconnexion de sites distants

> 🏠 **Site officiel** : [https://lynet.1yz.me](https://lynet.1yz.me) · **GitHub** : [github.com/yztcsn/lynet](https://github.com/yztcsn/lynet) · **Auteur** : yztcsn
>
> Serveur auto-hébergé pris en charge (ou serveur de heartbeat de l'auteur, prêt à l'emploi), aucune redirection de port - une fois le client installé, les machines se `ping`, se connectent en `ssh` et accèdent à n'importe quel port comme dans la même salle serveur. **Trois atouts majeurs** : perçage NAT de niveau ingénierie (candidats parallèles + perçage bidirectionnel + prédiction ±64, taux élevé de connexion directe sur les NAT courants), relais multi-niveaux (uniquement en cas d'échec, sans déchiffrement) et serveurs de heartbeat multiples + 255 segments isolés (toute topologie, connexion par nom).
>
> 中文: [README.md](README.md) · English: [README_EN.md](README_EN.md) · Русский: [README_RU.md](README_RU.md) · 日本語: [README_JA.md](README_JA.md) · Français: [README_FR.md](README_FR.md)

| Comparaison avec d'autres outils | 中文 | English | Русский |
| --- | --- | --- | --- |
| Tailscale / ZeroTier / WireGuard / EasyTier | [查看](COMPARISON.md) | [View](COMPARISON_EN.md) | [Смотреть](COMPARISON_RU.md) |

| Manuel d'utilisation détaillé | 中文 | English | Русский | 日本語 | Français |
| --- | --- | --- | --- | --- | --- |
| Liens | [阅读](MANUAL.md) | [Read](MANUAL_EN.md) | [Читать](MANUAL_RU.md) | [読む](MANUAL_JA.md) | [Lire](MANUAL_FR.md) |

> ## 🆕 Dernière version v2.0.5 : perçage NAT + relais + serveurs et segments multiples
>
> - **Interface admin** : panneau de mise à jour élargi avec recherche par nom/IP ; le choix du relais masque les machines injoignables en direct.
>
> - **Mise à jour ciblée des clients** : l'onglet « Mise à jour des clients » téléverse les paquets Windows / Linux et calcule le SHA256, puis envoie la mise à jour uniquement aux nœuds sélectionnés.
>
> - **Quatre modes de connexion** : direct par défaut ; en cas d'échec, choisissez un « relais client » (n'importe quel nœud en ligne) ou le « ★ Relais serveur » (le serveur transmet les enveloppes sans les déchiffrer), ou activez l'interrupteur global « Relais serveur par défaut ». Priorité : direct > relais client explicite > relais serveur explicite > interrupteur par défaut.
> - **Arrêt immédiat** : dès que « Direct » est sélectionné, le serveur rejette immédiatement les paquets de relais résiduels — sans attendre un heartbeat ni l'expiration d'un cache (logique serveur v2.0.5/v2.0.5).
> - **Administration** : colonne « Date d'adhésion » triable à trois états, trois derniers nœuds en rouge / vert / bleu, menu de relais avec option serveur et interrupteur par défaut.
> - **Surveillance du processus** : le package Windows utilise « au démarrage + toutes les 5 minutes » avec `IgnoreNew`, récupération en 5 minutes ; Linux systemd `Restart=always`.
> - **Appariement bidirectionnel** : les deux côtés percent en même temps, extrémités prflx de type ICE, prédiction ±64, canal IPv6 ; le « journal d'appariement » montre le chemin de chaque paire.
>
> Téléchargements : `client/` (Windows Go-headless, Linux), `installers/` (packages en un clic), `lynet-android-v2.0.5.apk` (signé). Voir les [notes de version](https://github.com/yztcsn/lynet/releases/tag/v2.0.5).

lynet est un outil de **réseau local virtuel inter-sites avec priorité au direct**. Il utilise une carte TUN pour placer des machines dispersées dans un même sous-réseau (`10.88.0.0/16`) ; les nœuds privilégient les connexions UDP directes. En cas d'échec, un relais client ou serveur peut être choisi dans l'administration ; le chiffrement de bout en bout s'applique toujours.

Par défaut, le serveur public joue le rôle de « serveur de heartbeat / coordination » : enregistrement, attribution d'IP virtuelles, échange d'adresses, signalisation NAT et diffusion de la configuration de relais — il **ne touche jamais à votre trafic**. Si le perçage échoue, l'administrateur choisit un relais client ou un relais serveur dans la page d'administration. Même avec un relais serveur, celui-ci ne fait que **transmettre les enveloppes `LYR`/`LYF` sans les déchiffrer** ; le chiffrement de bout en bout AES-256-GCM reste entre les pairs et le serveur ne voit aucun texte clair.

## Trois atouts majeurs

La force de lynet tient en trois points : **percer le NAT** (P2P direct), **rester fiable** (relais) et **s'adapter à toute topologie** (serveurs multiples + segments multiples).

### 1. Perçage NAT de niveau ingénierie - direct en priorité, taux de réussite élevé

- **Candidats parallèles** : adresses des interfaces locales, adresse publique observée par le serveur (façon STUN) et adresses peer-reflexive renvoyées par les pairs - sans dépendance à une adresse unique.
- **Perçage bidirectionnel simultané** : les deux côtés envoient des paquets UDP aux candidats adverses en même temps (ouverture symétrique de type ICE), couvrant les routeurs domestiques et les NAT d'entreprise.
- **Prédiction de port ±64** : devine les mappings croissants / décroissants des NAT symétriques, élargissant nettement les combinaisons perçables.
- **Notation des points d'extrémité** : les candidats sont classés par RTT et taux de réussite réels ; le chemin actif n'est repris que par les données / PONG. Un candidat mort est rétrogradé après 6 s sans réponse, avec 30 s de refroidissement.
- **Nouveau perçage** : si le chemin actif reste 3 s sans réponse, les paquets sont à nouveau envoyés à tous les candidats.
- **Nœuds publics sans perçage** : les nœuds disposant d'une IP publique sont marqués par le serveur et passent en priorité maximale ; un canal UDP IPv6 auxiliaire sur le même port fonctionne en parallèle et se désactive silencieusement sans IPv6.
- **Résultat** : la grande majorité des combinaisons NAT courantes se connectent directement, sans passer par le serveur. Le « journal d'appariement » de l'administration montre le point d'extrémité utilisé par chaque paire.

### 2. Relais de secours - uniquement en cas d'échec, sans déchiffrement

- **Quatre niveaux de connectivité** : direct > relais client désigné > ★ relais serveur > relais serveur par défaut, avec repli dans cet ordre.
- **Transfert aveugle** : le serveur ne fait que transmettre les enveloppes chiffrées `LYR` / `LYF` ; le chiffrement de bout en bout X25519 + AES-256-GCM reste entre les pairs - ni le relais ni l'administration ne voient le texte clair.
- **Arrêt immédiat** : repasser en « Direct » incrémente RelayEpoch et le serveur rejette aussitôt les paquets résiduels, sans attendre heartbeat ni expiration de cache.
- **Même segment uniquement** : l'autorisation du relais vérifie le `segment_id` des deux côtés ; les nœuds de segments différents ne peuvent pas contourner l'isolation via un relais.

### 3. Serveurs de heartbeat multiples + 255 segments isolés - toute topologie

- **Liens concurrents** : un client peut se connecter à plusieurs serveurs de heartbeat à la fois ; chaque lien = un serveur + un segment + une identité TUN / UDP propres, sans interaction entre eux.
- **255 segments /16** : un seul serveur peut créer `10.0.0.0/16` à `10.254.0.0/16` - 255 segments, 65 534 IP utilisables chacun, soit environ 16,71 millions de clients.
- **Connexion par nom** : chaque segment possède un nom d'adhésion unique ; sans ce nom, impossible d'entrer.
- **Isolation de bout en bout** : distribution des heartbeats, appariement du perçage, autorisation du relais et transfert des paquets filtrent tous sur `segment_id` - les nœuds de segments différents sont invisibles entre eux.
- **Opérations en masse** : migration groupée en conservant le suffixe IP, suppression groupée, restauration des nœuds supprimés, suppression groupée de la liste des refusés.

---


## Fonctionnalités clés

- **Direct en priorité** : par défaut en pur P2P ; le serveur gère uniquement l'enregistrement, la heartbeat, l'échange d'adresses, la signalisation de perçage et la diffusion de la configuration de relais.
- **Quatre modes de connexion** : direct > relais client > relais serveur > relais serveur par défaut. Le relais client est un autre nœud ; le relais serveur transmet les enveloppes sans déchiffrer. Le chiffrement de bout en bout s'applique dans les deux cas.
- **Arrêt immédiat** : repasser en « Direct » fait rejeter immédiatement les paquets de relais résiduels, sans heartbeat ni expiration de cache.
- **Vraie carte réseau virtuelle** : Wintun sous Windows, TUN noyau sous Linux. Après installation, `ping 10.88.x.y`, `ssh` et l'accès via un navigateur fonctionnent directement, sans proxy SOCKS5 ni redirection de port.
- **Auto-hébergement du serveur possible** : vous pouvez utiliser le serveur de heartbeat public de l'auteur (il suffit d'indiquer une adresse de serveur, le secret est récupéré automatiquement) ou déployer votre propre serveur privé comme décrit dans la section 3.
- **Chiffrement de bout en bout** : paire de clés statiques X25519 + clés de session HKDF-SHA256 + authentification des paquets AES-256-GCM ; mode de chiffrement intégral optionnel.
- **Perçage NAT automatique** : les adresses privées sont privilégiées pour les nœuds derrière le même NAT, avec reconnexion via les adresses publiques, maintien en vie bidirectionnel et re-perçage automatique en cas d'échec.
- **Interface d'administration Web** (serveur auto-hébergé) : renommer les nœuds, modifier les IP, désactiver/supprimer des nœuds et choisir le relais ; métadonnées uniquement, impossible de déchiffrer le trafic.
- **Multiplateforme** : Linux (amd64 / arm64), Windows (version Go sans interface).
- **Déploiement en un seul fichier** : le serveur et le client sont des exécutables uniques, sans dépendance d'exécution tierce.
- **Surveillance du processus** : le paquet Windows enregistre le démarrage au boot ainsi qu'une tâche de surveillance toutes les 5 minutes ; si le processus se termine de façon inattendue, il est relancé automatiquement. Sous Linux, c'est `Restart=always` de systemd qui s'en charge.

---

## Captures de la console d'administration Web

Un serveur auto-hébergé inclut une console d'administration Web (par défaut `http://IP_SERVEUR:19999`) pour gérer visuellement les nœuds, les stratégies de relais, l'isolation des segments, la migration du serveur et la mise à jour groupée des clients. La console ne lit/écrit que les métadonnées des nœuds et **ne peut déchiffrer aucun trafic**. Cliquez sur une image pour l'agrandir.

<table>
<tr>
<td align="center" width="50%"><b>Vue d'ensemble des nœuds</b><br><a href="screenshots/console-nodes.png"><img src="screenshots/console-nodes.png" width="430" alt="Vue des nœuds"></a><br>État · IP virtuelle · plateforme / version · adresse publique · colonne relais</td>
<td align="center" width="50%"><b>Stratégie de relais</b><br><a href="screenshots/console-relay.png"><img src="screenshots/console-relay.png" width="430" alt="Paramètres de relais"></a><br>Direct / suivre défaut / relais serveur / nœud précis + relais mutuel et relais désactivé</td>
</tr>
<tr>
<td align="center"><b>Journal d'appariement bidirectionnel</b><br><a href="screenshots/console-punch.png"><img src="screenshots/console-punch.png" width="430" alt="Journal d'appariement"></a><br>Candidats de perçage NAT et étapes d'appariement en temps réel</td>
<td align="center"><b>Gestion des segments</b><br><a href="screenshots/console-segments.png"><img src="screenshots/console-segments.png" width="430" alt="Gestion des segments"></a><br>Créer / renommer / définir par défaut · identifiant 0–254</td>
</tr>
<tr>
<td align="center"><b>Migration du serveur</b><br><a href="screenshots/console-migrate.png"><img src="screenshots/console-migrate.png" width="430" alt="Migration du serveur"></a><br>Nouvelle adresse après ré-authentification · les clients se reconnectent automatiquement</td>
<td align="center"><b>Mise à jour groupée des clients</b><br><a href="screenshots/console-update.png"><img src="screenshots/console-update.png" width="430" alt="Mise à jour des clients"></a><br>Téléverser le paquet · choisir les nœuds · déploiement ciblé</td>
</tr>
<tr>
<td align="center" colspan="2"><b>Connexion sécurisée</b><br><a href="screenshots/console-login.png"><img src="screenshots/console-login.png" width="430" alt="Connexion sécurisée"></a><br>Écoute locale · création du compte admin au premier lancement · session de 24 h</td>
</tr>
</table>

---

## 1. Démarrage rapide : auto-hébergement du serveur pris en charge

**Le serveur de heartbeat de l'auteur est utilisé par défaut, prêt à l'emploi.** Vous n'avez pas besoin d'acheter de serveur, de faire de déclaration ICP, ni d'ouvrir le moindre port entrant. Le serveur de heartbeat public de l'auteur ne sert qu'à vous aider, vous et vos coéquipiers, à **vous trouver mutuellement** (obtention des routes / échange d'adresses) ; les données réelles circulent directement entre vos machines. Pour un réseau entièrement privé, déployez votre propre serveur comme indiqué à la section 3.

### 1. Rejoindre le réseau

Installez le client sur chaque machine à interconnecter (les méthodes d'installation pour Windows et Linux sont décrites dans cette section) :

2. Faites un clic droit sur `install.bat` → **Exécuter en tant qu'administrateur** ;
3. L'adresse du serveur `47.108.48.69:7788` est intégrée au script ; celui-ci récupère automatiquement le secret réseau auprès du serveur, génère la configuration du nœud, crée une carte réseau virtuelle nommée `lynet`, lui attribue une adresse `10.88.x.y`, puis enregistre un démarrage automatique au boot.

> Vous souhaitez changer de serveur ? Modifiez simplement cette ligne en tête de `install.bat` :
> ```bat
> set "SERVER=47.108.48.69:7788"
> ```

### 2. Vérification

```powershell
lynet ip        # 本机虚拟 IP，例如 10.88.0.5
lynet peers     # 对端列表：虚拟 IP / 平台 / 是否直连 / RTT
ping 10.88.0.6  # 队友的虚拟 IP
```

Lorsque la colonne « Connexion directe » de `peers` indique « oui », le tunnel P2P est établi. Ensuite, `ssh root@10.88.0.6` et l'ouverture de `http://10.88.0.6:8080` dans un navigateur fonctionnent exactement comme sur un réseau local.

### 3. Remarques sur le serveur de heartbeat public

- Le sous-réseau par défaut est `10.88.0.0/16` ; lors de son adhésion, un nœud reçoit une adresse IP virtuelle **attribuée aléatoirement**, remplie par blocs `10.88.0.x` → `10.88.1.x` (aléatoire à l'intérieur d'un bloc), ce qui regroupe les adresses et facilite le dépannage. Les baux **ne sont plus permanents** : la suppression d'un nœud libère immédiatement son adresse, et les nœuds hors ligne depuis plus de 7 jours sont récupérés automatiquement (`lease_ttl_hours` est configurable). L'adresse d'origine est conservée pendant la reconnexion. Pour en changer, utilisez « Libérer l'IP » ou « Modifier l'IP » dans l'interface d'administration Web ;
- Le serveur a `open_join` activé : toute personne connaissant l'adresse peut `GET /api/join` pour récupérer le secret — **ce qui signifie que tous les nœuds d'un même serveur de heartbeat se voient et peuvent s'accéder mutuellement**. Si vous hébergez des services sensibles, limitez les sources avec le pare-feu de votre système ;
- Le serveur voit les métadonnées des nœuds (nom, IP virtuelle, adresse publique de sortie, etc.) mais **ne voit et ne transporte aucun trafic applicatif vous concernant** ;
- Si vous avez besoin d'un réseau entièrement privé (votre propre plage d'adresses, votre propre secret, votre propre console d'administration), auto-hébergez le serveur comme indiqué à la section 3.

---

## 2. Installation du client (Windows / Linux)

### Client Windows

Ce dépôt fournit une version préconfigurée ; **il suffit de modifier la ligne SERVER dans `install.bat`, puis de double-cliquer pour installer** :

| Répertoire | Version | Démarrage automatique | Interface |
| --- | --- | --- | --- |
| `client/windows-go-headless/` | Go, sans interface (recommandé pour les déploiements de masse) | Tâche planifiée SYSTEM au démarrage (session 0) | Aucune fenêtre, aucune icône dans la barre des tâches |

Cette version :
- récupèrent automatiquement le secret réseau depuis `http://<SERVER>/api/join` (si `open_join` est désactivé sur le serveur, indiquez-le avec `-Secret` dans `install.ps1`) ;
- utilisent le nom de l'ordinateur comme nom de nœud, créent une carte réseau virtuelle `lynet` (Wintun, MTU 1400) ;
- autorisent le programme / UDP 7789 / ICMP en entrée et classent la carte comme réseau privé ;
- enregistrent une tâche planifiée SYSTEM avec redémarrage automatique en cas de plantage.

**Installation** : clic droit sur `install.bat` → Exécuter en tant qu'administrateur.
**Désinstallation** : clic droit sur `uninstall.bat` → Exécuter en tant qu'administrateur. La configuration et l'identité du nœud sous `C:\ProgramData\lynet` sont conservées par défaut (l'identité reste inchangée après réinstallation). Pour un nettoyage complet, exécutez :

```powershell
powershell -ExecutionPolicy Bypass -File uninstall.ps1 -RemoveConfig
```

**Commandes courantes** (le répertoire du programme est ajouté au PATH système lors de l'installation) :

```powershell
lynet status     # 本机虚拟 IP、服务端连通性、在线节点数
lynet peers      # 对端列表与直连状态
lynet ip         # 只输出虚拟 IP
lynet restart    # 重启客户端
```

> Remarque : le script de désinstallation ne supprime pas automatiquement la carte réseau virtuelle Wintun `lynet` (afin d'éviter de retirer par erreur la carte d'une autre installation du client). Si nécessaire, retirez-la dans le Gestionnaire de périphériques.

### Client Linux

`client/linux/` contient des binaires précompilés amd64 / arm64 utilisant le TUN du noyau ; un service systemd est enregistré pour le démarrage automatique :

```bash
cd client/linux
sudo bash install.sh client -s 47.108.48.69:7788   # 默认作者心跳服务器，密钥自动领取
# 自建服务端且关闭 open_join 时：
sudo bash install.sh client -s <你的服务器IP> -k <密钥>
```

Le script crée la carte TUN noyau `lynet`, attribue une adresse `10.88.x.y`, installe le service systemd `lynet` et optimise les tampons UDP. Après installation, utilisez `lynet status` / `lynet peers` / `lynet ip` pour consulter l'état ; pour désinstaller, exécutez `sudo bash uninstall.sh`.

> Remplacez la valeur après `-s` par le `公网IP:7788` de votre serveur auto-hébergé pour basculer sur votre réseau privé.

---

## 3. Auto-hébergement du serveur (facultatif)

Pour un réseau entièrement privé, installez le serveur de coordination sur un serveur Linux disposant d'une adresse IP publique :

```bash
# amd64 / arm64 二进制都在 server/linux/ 目录
cd server/linux
sudo bash install.sh server
```

Le script d'installation :
- génère un secret réseau aléatoire (ou utilisez `-k <secret>`) et l'écrit dans `/etc/lynet/server.json` ;
- enregistre le service systemd `lynet-server` (démarrage au boot, redémarrage en cas de plantage) ;
- optimise les tampons UDP via `/etc/sysctl.d/99-lynet.conf` ;
- ouvre **7788 TCP + UDP** (enregistrement des nœuds / heartbeat / signalisation du perçage) et **19999 TCP** (administration Web) ;
- utilise `10.88.0.0/16` comme plage virtuelle par défaut.

À la fin de l'installation, le secret réseau et l'adresse d'administration Web `http://<公网IP>:19999` sont affichés. **Créez le compte administrateur et son mot de passe lors de la première visite**.

### Administration du serveur

```bash
lynet-server status      # 状态 + 在线节点
lynet-server nodes       # 节点表
lynet-server restart     # 重启
lynet-server logs 100    # 最近 100 行日志
lynet-server version
```

La console d'administration Web permet de renommer les nœuds, de modifier les IP virtuelles, de désactiver/supprimer des nœuds et de **libérer plusieurs IP en lot par sélection multiple** directement dans le tableau des nœuds (mise à jour à chaud chez les clients en 10 secondes). Les IP sont attribuées aléatoirement par blocs /24 ; les baux ne sont plus permanents : supprimer un nœud libère son adresse, et les nœuds hors ligne depuis plus de 7 jours sont supprimés avec leur bail. La console **ne voit que les métadonnées des nœuds et ne peut déchiffrer aucun trafic** ; même avec un relais serveur, celui-ci transmet les enveloppes sans les déchiffrer.

### Relais et appariement bidirectionnel

La colonne « Relais » du tableau des nœuds propose quatre modes, appliqués par priorité :

1. **Direct (par défaut)** — le serveur n'échange que les adresses et les signaux de perçage. Les deux côtés percent en même temps (extrémités prflx ICE + prédiction ±64 + canal IPv6) ; le « journal d'appariement » indique quelle extrémité chaque paire a utilisée et à quelle ronde elle s'est connectée.
2. **Relais client** — choisissez un nœud en ligne pour la cible. Le chemin retour est appris automatiquement ; le relais doit atteindre les deux extrémités, qui doivent être en **v1.0.18+**.
3. **★ Relais serveur** — pour les paires en NAT symétrique / CGNAT sans relais client utilisable. Le serveur transmet `LYR`/`LYF` sans déchiffrer ; AES-256-GCM est préservé.
4. **Relais serveur par défaut** — interrupteur global : repli automatique si le direct échoue et qu'aucun relais explicite n'est défini.

Repasser en « Direct » fait **immédiatement** rejeter les paquets de relais résiduels par le serveur (v2.0.5+).

### Connecter les clients à votre serveur

Pour les clients Windows, remplacez `SERVER` dans `install.bat` par votre propre `公网IP:7788`. Si vous avez désactivé `open_join` lors de l'auto-hébergement (ajoutez `"open_join": false` dans `/etc/lynet/server.json`), vous devez également indiquer `-Secret <votre secret>` dans `install.ps1`.

Client Linux (dans le répertoire `client/linux/`) :

```bash
cd client/linux
sudo bash install.sh client -s <你的服务器IP>        # 只需服务器地址，密钥自动领取
sudo bash install.sh client -s <IP> -k <密钥>        # open_join 关闭时手动指定
```

---

## 4. Principe de fonctionnement

1. **Enregistrement** : le client s'enregistre auprès du serveur avec le secret réseau et reçoit une IP virtuelle ; l'identité est une paire de clés statiques X25519 (`identity.json`).
2. **Heartbeat** : le client synchronise périodiquement la liste des nœuds et les adresses candidates ; le serveur enregistre l'`IP:port` publique de chaque nœud (mappage NAT).
3. **Perçage** : une fois les adresses candidates obtenues, les deux parties envoient simultanément des paquets punch chiffrés ; une réponse déchiffrable confirme la liaison directe, suivie de maintiens en vie périodiques.
4. **Relais de secours** : si la connexion directe échoue, le trafic emprunte le relais client ou serveur configuré (`lynet peers` indique la source) ; sans relais, les nœuds restent déconnectés. Le serveur ne déchiffre jamais.
5. **Plan de données** : le TUN noyau Linux / Wintun Windows envoie et reçoit des paquets IP bruts ; l'en-tête contient magic / version / type / ID des nœuds émetteur et récepteur / nonce.
6. **Chiffrement** : clé de session = X25519(clé privée locale, clé publique du pair) → HKDF-SHA256 ; AES-256-GCM intégral par défaut, avec `raw_mode` / `fast_mode` pour réduire la consommation CPU (voir section 7).

## 5. Configuration par défaut et performances

| Élément | Valeur par défaut | Remarques |
| --- | --- | --- |
| Plage d'adresses | `10.88.0.0/16` | Ne doit pas chevaucher les réseaux existants |
| MTU | `1400` | Identique aux deux extrémités ; ne pas dépasser 1420 sur un Ethernet sous-jacent de 1500 |
| Port des nœuds | `7788` | TCP enregistrement/heartbeat + UDP signalisation du perçage, même port |
| Écoute du client | `7789` | UDP |
| Administration Web | `19999` | Uniquement pour les serveurs auto-hébergés |
| Tampons UDP | 16 MiB | Réglage sysctl appliqué par le script d'installation |
| `raw_mode` | `true` | En-tête en clair après négociation, CPU minimal ; `false` rétablit le chiffrement intégral |
| `fast_mode` | `true` | Charge utile non chiffrée, en-tête authentifié seulement ; repli automatique avec les anciens nœuds |
| `blocked_ports` | `[9993]` | Évite les boucles de trafic avec d'autres outils de réseau |

> Si un réseau existant utilise également `10.88.x`, modifiez `cidr` dans le `server.json` du serveur pour une autre plage (par exemple `10.99.0.0/16`) et redémarrez.

## 6. Questions fréquentes

**Q : Puis-je l'utiliser sans IP publique / derrière un NAT ?**
Oui. C'est précisément l'objectif de conception. Les clients se connectent de manière proactive au serveur de heartbeat, puis joignent les pairs directement par perçage NAT, sans qu'aucun port entrant n'ait à être ouvert.

**Q : Le serveur peut-il voir mon trafic ou servir de point de saut ?**
Il ne voit pas le texte clair. Par défaut, le serveur ne gère que l'enregistrement, la heartbeat et l'échange d'adresses ; si l'administrateur choisit explicitement un relais serveur, celui-ci ne fait que transmettre des enveloppes chiffrées. Sans relais, un échec de perçage signifie l'absence de connexion.

**Q : `lynet peers` affiche toujours « non » ?**
Lorsque les deux parties sont derrière un NAT symétrique (certains réseaux 4G/5G ou sorties d'entreprise), le perçage est impossible : c'est une limite inhérente au P2P pur. Pour des pairs derrière le même NAT, vérifiez si votre routeur prend en charge le bouclage NAT (hairpin).

**Q : J'ai une IP après l'installation, mais je ne peux pas pinguer les pairs ?**
Vérifiez que le pare-feu système autorise ICMP et la carte `lynet`. Le script d'installation Windows l'autorise automatiquement, mais sur un système neuf la carte peut être classée comme « réseau public » : changez-la manuellement en « réseau privé ».

**Q : Y a-t-il conflit avec ZeroTier / Tailscale ?**
Aucun conflit : lynet utilise sa propre carte réseau virtuelle indépendante. Le seul risque est un chevauchement de plages d'adresses ; modifiez `cidr` comme indiqué à la section 5.

**Q : Que se passe-t-il si le serveur de heartbeat tombe en panne ?**
Les connexions directes déjà établies ne sont pas affectées (les données ne passent pas par le serveur) ; une fois le serveur rétabli, les nœuds se réenregistrent automatiquement.

## 7. Structure du dépôt

```
github_release/
├── README.md / README_EN.md / README_RU.md / README_JA.md / README_FR.md
├── COMPARISON.md / COMPARISON_EN.md / COMPARISON_RU.md   # 同类软件对比
├── source/                         # code source complet (Go, IP du serveur supprimée)
├── server/linux/                   # 自建服务端（可选）
│   ├── lynet-server-linux-amd64
│   ├── lynet-server-linux-arm64
│   ├── install.sh
│   └── uninstall.sh
└── client/
    ├── linux/                      # Linux 客户端（amd64 / arm64 + 安装脚本）
    └── windows-go-headless/        # Go 无界面客户端（预配置 SERVER）
```

## 8. Licence et avertissement

Ce projet est fourni « en l'état », sans aucune garantie expresse ou implicite. Les utilisateurs doivent évaluer eux-mêmes son adéquation avec leur environnement réseau et se conformer aux lois et réglementations locales. Le serveur de heartbeat public fourni par l'auteur est un service de commodité, sans garantie de disponibilité, de stabilité ou de sécurité ; l'auto-hébergement du serveur est recommandé en production.

---

**Nom du projet** : lynet — Réseau local virtuel · Interconnexion de sites distants · **GitHub** : yztcsn
