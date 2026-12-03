# z2m-donoff

Мост из [zigbee2mqtt](https://www.zigbee2mqtt.io/) в экосистему DONOFF: устройство Zigbee видно в панели
DONOFF как обычное устройство DONOFF — с датчиками, статусом и ответами на `in/params`.

> **Ранняя стадия разработки.** Мост показывает значения устройства Zigbee в DONOFF, отвечает на `sh …`
> и включает/выключает реле (`r11`/`r10`). Других настроек (уставки термостатов, расписания) ещё нет,
> они отвечают `E:params error`. Проверен на двух устройствах: модуль Zigbee с прошивкой PTVO и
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
- другие `имя=значение` → `E:params error`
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
