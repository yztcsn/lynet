# lynet — Réseau local virtuel · Interconnexion de sites distants

> Prise en charge de l'auto-hébergement du serveur (ou utilisation du serveur de heartbeat de l'auteur, prêt à l'emploi), aucun relais par défaut (un relais entre nœuds peut être défini manuellement dans la page d'administration), aucune redirection de port à configurer — une fois le client installé, les machines peuvent se `ping`, se connecter en `ssh` et accéder à n'importe quel port comme si elles étaient dans la même salle serveur.
>
> 中文: [README.md](README.md) · English: [README_EN.md](README_EN.md) · Русский: [README_RU.md](README_RU.md) · 日本語: [README_JA.md](README_JA.md) · Français: [README_FR.md](README_FR.md)

| Comparaison avec d'autres outils | 中文 | English | Русский |
| --- | --- | --- | --- |
| Tailscale / ZeroTier / WireGuard / EasyTier | [查看](COMPARISON.md) | [View](COMPARISON_EN.md) | [Смотреть](COMPARISON_RU.md) |

> ## 🆕 Dernière version v1.0.23 : migration du serveur de heartbeat + affichage de la version des clients dans la page d'administration
>
> - **Migration du serveur de heartbeat** : la page d'administration du serveur auto-hébergé comporte un nouvel onglet « Migration du serveur ». Après avoir saisi à nouveau les identifiants du compte administrateur, il est possible de diffuser une nouvelle adresse de serveur de heartbeat ; si aucun port n'est indiqué, le port par défaut est utilisé. Lors de la prochaine heartbeat, les clients reçoivent l'instruction et récupèrent automatiquement le secret réseau, redemandent une adresse IP virtuelle et reconstruisent la connexion, comme lors d'une première installation.
> - **Découverte automatique en cas de serveur introuvable** : lorsqu'un client ne parvient pas à joindre le serveur de heartbeat, il consulte la page de découverte publique (`https://example.invalid/discovery1`, qui renvoie `203.0.113.100:7788` dans l'exemple) pour obtenir l'adresse et effectuer la même initialisation.
> - **Colonne version dans la page d'administration** : le tableau des nœuds affiche directement la version actuelle signalée par chaque client, ce qui permet de vérifier d'un coup d'œil si la mise à jour a pris effet.
> - **Versions précédentes** : relais manuel entre nœuds, routes inverses automatiques, protection contre le rafraîchissement automatique de la page d'administration, renvoi d'extrémités prflx de type ICE, prédiction de port ±64, perçage NAT bidirectionnel ciblé, persistance du jeton + récupération de clé publique, connexion directe auxiliaire IPv6.
>
> Téléchargements : `client/` (Windows C++ / Go-headless, Linux), `installers/` (packages en un clic), `lynet-android-v1.0.23.apk` (signé). Voir les [notes de version](https://github.com/yztcsn/lynet/releases/tag/v1.0.23).

lynet est un outil de **réseau local virtuel inter-sites en pur P2P**. Il utilise une carte réseau virtuelle TUN pour placer des machines dispersées dans un même sous-réseau (`10.88.0.0/16`) ; les nœuds établissent des connexions UDP directes entre eux, et le trafic **ne passe par aucun serveur de relais**.

Le serveur public ne joue ici que le rôle de « serveur de heartbeat / serveur de coordination » : enregistrement des nœuds, attribution d'adresses IP virtuelles, échange d'adresses, signalisation du perçage NAT et diffusion de la configuration de relais. Il **ne comporte aucun chemin de code pour le transfert de données** ; même si le serveur est compromis, un attaquant ne peut ni voir ni relayer le moindre trafic vous concernant. Si le perçage échoue, la connexion reste indisponible par défaut ; pour l'établir, l'administrateur doit **désigner manuellement un nœud comme relais pour un autre** dans la page d'administration. Les données circulent uniquement entre les nœuds : il n'existe aucun « repli automatique vers un relais côté serveur ».

## Fonctionnalités clés

- **Pur P2P, aucun relais côté serveur** : le serveur ne gère que l'enregistrement, la heartbeat, l'échange d'adresses, la signalisation du perçage et la diffusion de la configuration de relais ; le plan de données n'existe qu'entre les clients.
- **Relais manuel optionnel** : la page d'administration permet de choisir un nœud relais pour un nœud donné ; il n'est activé que lorsque ce nœud ne peut pas joindre directement sa cible, et les données sont relayées par le nœud relais, sans que le serveur ne touche au trafic.
- **Vraie carte réseau virtuelle** : Wintun sous Windows, TUN noyau sous Linux. Après installation, `ping 10.88.x.y`, `ssh` et l'accès via un navigateur fonctionnent directement, sans proxy SOCKS5 ni redirection de port.
- **Auto-hébergement du serveur possible** : vous pouvez utiliser le serveur de heartbeat public de l'auteur (il suffit d'indiquer une adresse de serveur, le secret est récupéré automatiquement) ou déployer votre propre serveur privé comme décrit dans la section 3.
- **Chiffrement de bout en bout** : paire de clés statiques X25519 + clés de session HKDF-SHA256 + authentification des paquets AES-256-GCM ; mode de chiffrement intégral optionnel.
- **Perçage NAT automatique** : les adresses privées sont privilégiées pour les nœuds derrière le même NAT, avec reconnexion via les adresses publiques, maintien en vie bidirectionnel et re-perçage automatique en cas d'échec.
- **Interface d'administration Web** (serveur auto-hébergé) : renommer les nœuds, modifier les IP virtuelles, désactiver/supprimer des nœuds ; métadonnées uniquement, aucune capacité de traitement du trafic.
- **Multiplateforme** : Linux (amd64 / arm64), Windows (version C++ / version Go sans interface).
- **Déploiement en un seul fichier** : le serveur et le client sont des exécutables uniques, sans dépendance d'exécution tierce.

---

## 1. Démarrage rapide : auto-hébergement du serveur pris en charge

**Le serveur de heartbeat de l'auteur est utilisé par défaut, prêt à l'emploi.** Vous n'avez pas besoin d'acheter de serveur, de faire de déclaration ICP, ni d'ouvrir le moindre port entrant. Le serveur de heartbeat public de l'auteur ne sert qu'à vous aider, vous et vos coéquipiers, à **vous trouver mutuellement** (obtention des routes / échange d'adresses) ; les données réelles circulent directement entre vos machines. Pour un réseau entièrement privé, déployez votre propre serveur comme indiqué à la section 3.

### 1. Rejoindre le réseau

Installez le client sur chaque machine à interconnecter (les méthodes d'installation pour Windows et Linux sont décrites dans cette section) :

1. Téléchargez l'intégralité du répertoire `client/windows-go-headless/` (version sans interface), `client/windows-cpp/` (version C++) ou `client/linux/` (Linux) depuis ce dépôt ;
2. Faites un clic droit sur `install.bat` → **Exécuter en tant qu'administrateur** ;
3. L'adresse du serveur `YOUR_SERVER_IP:7788` est intégrée au script ; celui-ci récupère automatiquement le secret réseau auprès du serveur, génère la configuration du nœud, crée une carte réseau virtuelle nommée `lynet`, lui attribue une adresse `10.88.x.y`, puis enregistre un démarrage automatique au boot.

> Vous souhaitez changer de serveur ? Modifiez simplement cette ligne en tête de `install.bat` :
> ```bat
> set "SERVER=YOUR_SERVER_IP:7788"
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

Ce dépôt fournit deux versions préconfigurées ; **pour les deux, il suffit de modifier la ligne SERVER dans `install.bat`, puis de double-cliquer pour installer** :

| Répertoire | Version | Démarrage automatique | Interface |
| --- | --- | --- | --- |
| `client/windows-go-headless/` | Go, sans interface (recommandé pour les déploiements de masse) | Tâche planifiée SYSTEM au démarrage (session 0) | Aucune fenêtre, aucune icône dans la barre des tâches |
| `client/windows-cpp/` | C++, consommation CPU réduite | Tâche planifiée SYSTEM au démarrage | Aucune icône dans la barre des tâches |

Les deux versions :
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
sudo bash install.sh client -s YOUR_SERVER_IP:7788   # 默认作者心跳服务器，密钥自动领取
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

La console d'administration Web permet de renommer les nœuds, de modifier les IP virtuelles, de désactiver/supprimer des nœuds et de **libérer plusieurs IP en lot par sélection multiple** directement dans le tableau des nœuds (mise à jour à chaud chez les clients en 10 secondes). Les IP sont attribuées aléatoirement par blocs /24 ; les baux ne sont plus permanents : supprimer un nœud libère son adresse, et les nœuds hors ligne depuis plus de 7 jours sont supprimés avec leur bail. La console **ne voit que les métadonnées des nœuds et n'a aucune capacité de transfert de trafic**.

### Désigner manuellement un relais pour les clients

Dans la colonne « Relais » du tableau des nœuds, choisissez un nœud relais pour le nœud cible (ou conservez « Connexion directe »). Cas typique : A peut joindre directement B, B peut joindre directement C, mais A ne peut pas joindre directement C — une fois le relais de C défini sur B, le trafic A→C est transféré par B et le chemin retour est appris automatiquement. La configuration est diffusée aux clients lors de la prochaine heartbeat, soit environ 10 secondes plus tard.

Attention : le nœud relais et le nœud source doivent tous deux être mis à jour vers **v1.0.18 ou une version supérieure** ; les anciens clients ne comprennent pas les paquets de relais. Le nœud relais doit pouvoir joindre directement la source et la cible. Le serveur ne fait que diffuser la configuration de relais et ne transfère aucun trafic applicatif.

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
4. **Aucun relais** : si la connexion directe échoue, les tentatives se poursuivent (`lynet peers` affiche « non »). Le serveur ne comporte aucun chemin de transfert de données.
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
Non. Le code du serveur ne comporte aucun chemin de transfert de données ; il ne gère que l'enregistrement, la heartbeat et l'échange d'adresses. Si le perçage échoue, la connexion n'a pas lieu.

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
├── source/                         # 完整源码（C++ / Go，已去除公网服务器 IP）
├── server/linux/                   # 自建服务端（可选）
│   ├── lynet-server-linux-amd64
│   ├── lynet-server-linux-arm64
│   ├── install.sh
│   └── uninstall.sh
└── client/
    ├── linux/                      # Linux 客户端（amd64 / arm64 + 安装脚本）
    ├── windows-cpp/                # C++ 客户端（预配置 SERVER）
    └── windows-go-headless/        # Go 无界面客户端（预配置 SERVER）
```

## 8. Licence et avertissement

Ce projet est fourni « en l'état », sans aucune garantie expresse ou implicite. Les utilisateurs doivent évaluer eux-mêmes son adéquation avec leur environnement réseau et se conformer aux lois et réglementations locales. Le serveur de heartbeat public fourni par l'auteur est un service de commodité, sans garantie de disponibilité, de stabilité ou de sécurité ; l'auto-hébergement du serveur est recommandé en production.

---

**Nom du projet** : lynet — Réseau local virtuel · Interconnexion de sites distants · **GitHub** : yztcsn
