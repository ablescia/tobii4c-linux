# API D-Bus del Tobii 4C

Il processo `tobii4c run -dbus` possiede il nome **`org.tobii4c.Tracker`**
sul bus di sessione dell'utente. L'oggetto **`/org/tobii4c/Tracker`**
espone l'interfaccia **`org.tobii4c.Tracker`**. D-Bus serve per il
controllo e il passaggio dei descrittori; ogni lettore riceve i campioni
direttamente su un socket Unix dedicato.

## Avvio e diagnosi

Compilare da questa directory con Go e gli header di libusb. Il bus e i
socket usano `github.com/godbus/dbus/v5` e `golang.org/x/sys/unix` in Go
puro; cgo serve per l'accesso USB. La connessione riceve gli eventi senza
timer di polling. Il driver chiude la propria copia del descrittore del
lettore quando godbus ritira il numero di serie della risposta, dopo
l'invio. I socket chiusi vengono rimossi al prossimo campione oppure alla
prossima richiesta di apertura se il tracker è inattivo.

```sh
make install install-service
# Solo se manca la regola per l'accesso USB:
make install-udev
systemctl --user enable tobii4c
systemctl --user restart tobii4c
busctl --user introspect org.tobii4c.Tracker /org/tobii4c/Tracker
busctl --user call org.tobii4c.Tracker /org/tobii4c/Tracker org.tobii4c.Tracker GetDeviceInfo
busctl --user monitor org.tobii4c.Tracker
```

Il servizio usa `Type=dbus`; il nome è disponibile anche durante la ricerca
del dispositivo. Verificare `Connected` prima di aspettarsi campioni.
`systemctl --user cat tobii4c` mostra anche gli override: se ridefiniscono
`ExecStart`, devono includere `-dbus`. La riga di comando tradizionale
mantiene UDP, e l'unit fornita abilita entrambe le uscite. Per usare solo
D-Bus e disattivare la stima della testa, salvare questo override in
`~/.config/systemd/user/tobii4c.service.d/gaze.conf`, poi eseguire
`systemctl --user daemon-reload` e `systemctl --user restart tobii4c`:

```ini
[Service]
ExecStart=
ExecStart=%h/.local/bin/tobii4c run -dbus -udp "" -display-mm saved -calibration saved -headpose off -log-format json
```

## Metodi

| Metodo | Risultato | Comportamento |
|---|---|---|
| `GetDeviceInfo()` | `ss` | Modello e firmware, stringhe vuote se ignoti. |
| `OpenStream()` | `h` | Un descrittore Unix `SOCK_SEQPACKET` per il chiamante. Chiuderlo per disiscriversi. |
| `StartCalibration()` | nessuno | Accetta la richiesta asincrona di apertura della finestra interattiva sul monitor primario. |

`StartCalibration` richiede un tracker connesso e `DISPLAY` nella
sessione del servizio (X11 o XWayland). Gli errori dell'interfaccia sono
`.Unavailable` e `.Busy`. Per aprire la finestra:

```sh
busctl --user call org.tobii4c.Tracker /org/tobii4c/Tracker org.tobii4c.Tracker StartCalibration
```

Il servizio rilascia l'USB, avvia `tobii4c calibrate` e attende la
chiusura della finestra. Durante la pausa `Connected` diventa falso,
ma i socket restano aperti. Al termine rilegge gli argomenti di
configurazione originali e riapre il tracker. Usare `-display-mm saved`
e `-calibration saved` per caricare le modifiche della finestra.
Controllare `Connected` e `Calibrated` dopo la riconnessione.

## Proprietà e segnali

Le proprietà sono in sola lettura tramite `org.freedesktop.DBus.Properties`
(`Get`, `GetAll`, `PropertiesChanged`).

| Proprietà | Tipo | Significato |
|---|---|---|
| `Connected` | `b` | Sessione USB pronta per lo streaming. |
| `Calibrated` | `b` | Il driver ha applicato con successo il blob configurato nella sessione attuale. Non misura l'accuratezza né rileva una calibrazione preesistente. |
| `Calibrating` | `b` | Richiesta di calibrazione in corso, inclusa la finestra interattiva. |
| `Model`, `FirmwareVersion` | `s` | Come `GetDeviceInfo`. |
| `Presence` | `y` | 0 sconosciuta, 1 assente, 2 presente. |

Segnali: `DeviceConnected()`, `DeviceDisconnected()`, `PresenceChanged(y)`
e `CalibrationFinished(b)`. Il booleano indica uscita regolare della
finestra e rilettura della configurazione riuscita. Può essere vero anche
se l'utente ha chiuso senza salvare. I segnali non contengono coordinate.

## Lettura dei campioni

Esempio completo: [examples/recv_dbus.py](examples/recv_dbus.py), richiede
PyGObject (`python-gobject` su Arch, `python3-gi` su Debian).

```sh
python3 examples/recv_dbus.py
```

Con GIO il valore `h` è un indice nella `GUnixFDList` della risposta.
Usare `call_with_unix_fd_list_sync` oppure la versione asincrona, poi
`fds.get(index)` per ottenere il descrittore da chiudere. Non esiste un
percorso `.sock`. Ricevere un messaggio alla volta con `recv(256)`:
un buffer troppo piccolo tronca il messaggio. Ogni campione è un
[T4CG v2 di 192 byte little-endian](README.md#formato-udp-t4cg-v2).
Controllare magic e versione, il bit 0 del `uint16` a offset 6 e poi i
due `float32` a offset 32: (0,0) in alto a sinistra, (1,1) in basso a
destra. Valori esterni indicano uno sguardo fuori schermo. Controllare i
flag di ciascun campo: il firmware 2.27 non fornisce tutti i dati.

* Fino a 64 socket simultanei, poi `org.freedesktop.DBus.Error.LimitsExceeded`.
  Un client lento perde i nuovi campioni quando il suo buffer è pieno.
  La coda comune di 8 pacchetti protegge l'acquisizione se il bus rallenta.
  Il numero di sequenza a offset 8 permette di rilevare le lacune.
* Un'interruzione USB sospende i dati. Un riavvio del processo chiude
  i socket: su EOF o errore attendere il nuovo proprietario del nome
  (`NameOwnerChanged` o `Gio.bus_watch_name`) e richiamare `OpenStream`.
* I processi autorizzati a chiamare il servizio sul bus utente possono
  leggere i dati oculari e avviare la calibrazione senza conferma aggiuntiva.
  Evitare di inoltrare il bus o i descrittori a processi non fidati.
* `make test` usa un bus privato per verificare la consegna simultanea,
  un lettore lento, il recupero dei descrittori, il limite dei client
  e il rifiuto della seconda calibrazione. Questo test
  viene saltato se mancano `dbus-run-session` o PyGObject.
