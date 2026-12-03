# z2m-donoff

Мост из [zigbee2mqtt](https://www.zigbee2mqtt.io/) в экосистему DONOFF: устройство Zigbee видно в панели
DONOFF как обычное устройство DONOFF — с датчиками, статусом и ответами на `in/params`.

> **Ранняя стадия разработки.** Мост показывает значения устройства Zigbee в DONOFF, отвечает на `sh …`
> включает/выключает реле (`r11`/`r10`) и ведёт их по расписаниям DONOFF (`lschm`, `cschm`, `aofs`).
> Уставок термостатов ещё нет, они отвечают `E:params error`. Проверен на двух устройствах: модуль Zigbee с прошивкой PTVO и
> счётчиком JSY, розетка Tuya TS011F. Формат настройки может меняться.

```
устройство Zigbee ──► zigbee2mqtt ──► MQTT zigbee2mqtt/<устройство>
                                              │
                                         z2m-donoff
                                              │
                         MQTT /<user>/<dev_id>/out/...  ◄──►  in/params
                                              │
                                       панель DONOFF
```

Первое применение — счётчик JSY1003F на NAPI-C: JSY → шлюз Modbus TCP (mbusgw-t2r) → modlink →
модуль Zigbee E18 с прошивкой PTVO (Modbus-мастер) → zigbee2mqtt → z2m-donoff → `/donoff/jsyzb1/`.

## Что публикуется

Топики и форматы — как у прошивки donoff2 (`doutput_mqtt.h`):

| Топик | Что |
|---|---|
| `out/sensors/<имя>` | значение числом, `log10(mult)` знаков после точки; `-127` — нет данных дольше `stale` секунд |
| `out/sensors/<имя>_json` | `{"timestamp","s_type","name","val","mult"}` — только при сверенных часах и свежих данных |
| `out/sensors/<group>` | все значения одним JSON (например `jsy_json`) — только при сверенных часах |
| `out/status` | `online` (retained); Last Will `offline` |
| `out/meta` | тип, версия, список датчиков с единицами и `mult` (retained) |
| `out/relays/rN` | `1`/`0`, каждый цикл и сразу при изменении; до первого сообщения устройства — не публикуется |
| `out/time_comm`, `out/time_down` | сколько реле включено / выключено, как у donoff2 |
| `out/time_up` | время работы моста, `чч:мм:сс` |

Публикуется каждые `interval` секунд (по умолчанию 10).

## in/params

Ответы уходят в `out/info`, правила — как у donoff2:

- `sh <датчик>` → `jsy_voltage=230.12`
- `sh time` → `I:S=<1|0>,T=<час>:<мин>:<год>`; `S=1` — часы сверены NTP (по `adjtimex` ядра)
- `sh devtype`, `sh ver`, `sh sensors`, `sh source`, `sh age` (секунд с последнего сообщения zigbee2mqtt)
- неизвестное `sh` → `E: sh param not recognized`
- `r11` / `r10` (`r21`, ... для других реле) → `zigbee2mqtt/<устройство>/set {"state":"ON"}`; ответ приходит,
  когда устройство само сообщит новое состояние: `I:R1=ON` / `I:R1=OFF`; нет подтверждения за 5 с —
  `E:R1 no answer from zigbee`; реле, которого нет, — `I:R2=DISABLED`
- `sh r1` → `I:R1=ON` / `OFF` / `UNKNOWN` (устройство ещё не сообщило состояние)
- расписания — см. ниже
- другие `имя=значение` → `E:params error`

## Расписания

Как у donoff2 (`drule.h`, `dcommands.h`), для реле 1 и 2. Устройство Zigbee расписаний DONOFF не знает,
поэтому их выполняет мост: раз в секунду решает, должно ли реле быть включено, и сам шлёт команду в
zigbee2mqtt. Изменение реле уходит в `out/log` как у прошивки: `L:r1:ON, lschm,on`, `L:r1:OFF, aofs,off`,
`L:r1:ON, from publisher` (команда `r11`), `L:r1:OFF, zigbee` (кнопкой на самом устройстве).

| Команда | Что |
|---|---|
| `lschm=N` (`lschm1`, `schm1`), `lschm2=N` | схема реле: 0 — нет (реле выключается), 1–20 — готовые схемы donoff2, 99 — `cschm1`, 100 — `cschm2` |
| `cschm1=0` / `=1`, `cschm1=<час>:<0\|1>` | своя схема 99 (`cschm2` — 100): все часы выкл/вкл или один час |
| `om1=<24 знака 0/1>`, `om2=...` | своя схема целиком, первый знак — час 0 |
| `aofs=S` (`aofs1`), `aofs2=S` | 0–1200 с: любое включение реле кончается через S секунд; со схемой — включение один раз в начале часа («полив») |
| `nosync1=0\|1`, `nosync2` | схема при несверенных часах: 0 — реле выкл, 1 — вкл (схемы 1 и 2 часы не нужны) |
| `tz=N` | часовой пояс схем, −15…15, по умолчанию 3 |
| `resethour1`, `resethour2` | забыть час последнего включения (для `aofs`) |
| `sh lschm`, `sh aofs`, `sh schma` (`схема:aofs`), `sh cschm1`, `sh tz`, ... | как у donoff2 |

Ответы — как у прошивки: `N:lschm=5`, `N:V[7]=1`, `N:CCSCM1=1`, `N:ONOFFMATRIX saved`, `E:params error`,
`E:not set, INT wait`. Настройки сохраняются, как у прошивки, только с `;` в конце (`lschm=5;`) или
командой `save` — в `state_dir` (по умолчанию `/var/lib/z2m-donoff`, файл `<user>_<dev_id>.json`).

Ограничение: расписание живёт в мосту. Если пропадёт связь Zigbee или остановится мост, устройство
останется в последнем состоянии.
- `;` в конце снимается; команда (не вопрос) раньше чем через 1 с после предыдущей → `DDOS CHECK`

## Настройка

`/etc/z2m-donoff/config.json`, пример — [packaging/config.example.json](packaging/config.example.json).

- `source` — брокер zigbee2mqtt, `target` — брокер DONOFF (`server`, `user`, `password_file`).
  `password_file` без пути ищется в `$CREDENTIALS_DIRECTORY` (systemd `LoadCredential`), иначе рядом с настройкой.
- `devices[]` — устройство zigbee2mqtt (`z2m`) → устройство DONOFF (`user`, `dev_id`).
- `sensors[]` — значение из одного или двух полей сообщения zigbee2mqtt (`fields`, два поля — старшее и младшее
  слово 32-битного числа): `value = raw / div`, публикуется с множителем `mult` (по умолчанию `div`).
  `signed` — одно слово как int16. `s_type`, `key`, `unit`, `reg` — как у датчиков donoff2.
- `relays[]` — реле `r1`, `r2`, ... по порядку: свойство zigbee2mqtt (`property`, обычно `state`) и его значения
  `on`/`off` (по умолчанию `ON`/`OFF`).
- `state_dir` — где хранить сохранённые настройки (расписания), по умолчанию `/var/lib/z2m-donoff`.
- `poll` — раз в сколько секунд просить устройство прислать состояние (`/get`); нужно устройствам, которые
  шлют данные только при изменении (розетки). `get` — какие свойства просить, по умолчанию свойства реле.

Проверить настройку: `z2m-donoff -check -config /etc/z2m-donoff/config.json`.

## Сборка и установка

```sh
./build.sh            # vet, тесты, dist/z2m-donoff-linux-{arm64,amd64}
install -m 755 dist/z2m-donoff-linux-arm64 /usr/bin/z2m-donoff
install -d /etc/z2m-donoff
install -m 644 packaging/config.example.json /etc/z2m-donoff/config.json
install -m 600 /dev/stdin /etc/z2m-donoff/target.pass <<< 'пароль брокера DONOFF'
install -m 644 packaging/z2m-donoff.service /etc/systemd/system/
systemctl daemon-reload && systemctl enable --now z2m-donoff
```

Служба работает без root (`DynamicUser`), пароль ей отдаёт systemd через `LoadCredential`.

## Дальше

Запись в устройства (термостаты, реле): таблица «команда DONOFF → свойство zigbee2mqtt»
(`ctempl=21` → `zigbee2mqtt/<устройство>/set {"occupied_heating_setpoint":21}`), подтверждение по
состоянию из zigbee2mqtt.

## Лицензия

MIT, см. [LICENSE](LICENSE).
