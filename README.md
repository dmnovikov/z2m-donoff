# z2m-donoff

Мост из [zigbee2mqtt](https://www.zigbee2mqtt.io/) в экосистему DONOFF: устройство Zigbee видно в панели
DONOFF как обычное устройство DONOFF — с датчиками, статусом и ответами на `in/params`.

> **Ранняя стадия разработки.** Мост показывает значения устройства Zigbee в DONOFF, отвечает на `sh …`,
> включает/выключает реле (`r11`/`r10`), ведёт их по расписаниям DONOFF (`lschm`, `cschm`, `aofs`)
> и термостатом (`hotter`, `cooler`) по датчику устройства или по температуре другого устройства DONOFF. Проверен на двух устройствах: модуль Zigbee с прошивкой PTVO и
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
| `out/status` | `online` / `offline` (retained): `offline` — устройство пропало (zigbee2mqtt сообщил `offline` в `<устройство>/availability`, нет сообщений дольше `stale`, сам zigbee2mqtt остановлен — `bridge/state` `offline` — или потеряна связь с его брокером); Last Will моста `offline` |
| `out/meta` | тип, версия, список датчиков с единицами и `mult` (retained) |
| `out/relays/rN` | `1`/`0`, каждый цикл и сразу при изменении; до первого сообщения устройства и пока оно пропало — не публикуется |
| `out/time_comm`, `out/time_down` | сколько реле включено / выключено, как у donoff2; пока устройство пропало — не публикуются |
| `out/time_up` | время работы моста, `чч:мм:сс` |

Публикуется каждые `interval` секунд (по умолчанию 10).

Пока устройство пропало, мост ведёт себя как DONOFF без связи: публикует только `out/status = offline`,
на `in/params` не отвечает, расписание и термостат команд не шлют. С первым сообщением устройства — снова `online` и всё как обычно.

## in/params

Ответы уходят в `out/info`, правила — как у donoff2:

- `sh <датчик>` → `jsy_voltage=230.12`
- `sh time` → `I:S=<1|0>,T=<час>:<мин>:<год>`; `S=1` — часы сверены NTP (по `adjtimex` ядра)
- `sh devtype`, `sh ver`, `sh sensors`, `sh source`, `sh age` (секунд с последнего сообщения zigbee2mqtt)
- неизвестное `sh` → `E: sh param not recognized`
- `r11` / `r10` (`r21`, ... для других реле) → `zigbee2mqtt/<устройство>/set {"state":"ON"}`; ответ приходит,
  когда устройство само сообщит новое состояние: `I:R1=ON` / `I:R1=OFF`; нет подтверждения за 5 с —
  `E:R1 no answer from zigbee`; реле, которого нет, — `I:R2=DISABLED`
- `sh r1` → `I:R1=ON` / `OFF` / `UNKNOWN` (устройство ещё не сообщило состояние или пропало)
- расписания и термостат — см. ниже
- `;` в конце — сохранить настройку; команда (не вопрос) раньше чем через 1 с после предыдущей → `DDOS CHECK`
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
командой `save` (ответ `N: saved` / `E: not saved`) — в `state_dir` (по умолчанию `/var/lib/z2m-donoff`, файл `<user>_<dev_id>.json`).

Пока устройство пропало, расписание и `aofs` команд ему не шлют. Ограничение: расписание живёт в мосту. Если пропадёт связь Zigbee или остановится мост, устройство
останется в последнем состоянии.

## Термостат

Как у donoff2 (`DRuleHotter`, `DRuleCooler`, `dremote.h`), реле 1. Его тоже ведёт мост.

| Команда | Что |
|---|---|
| `hotter=1` (`h`) | нагрев: уровень днём `dtempl`, ночью `ntempl` (день — часы схемы `cschm1`), без часов `ctempl` |
| `hotter=2` | нагрев: уровень каждого часа из `tmatrix`, без часов `ctempl` |
| `cooler=1` | охлаждение, уровень как у `hotter=1` |
| `termostat=0` | выключить термостат (и реле) |
| `ctempl`, `dtempl`, `ntempl`, `atempl=` (все три) | уровни: меньше 100 — градусы, иначе сотые (`2150` = 21.5) |
| `tdelta=N` | гистерезис: меньше 50 — десятые, иначе сотые; по умолчанию 10 = 1 °C |
| `tmatrix=22`, `tmatrix=<час>:<уровень>` | уровни по часам для `hotter=2` |
| `tsensor=<имя>` / `tsensor=-` | какую температуру держать: датчик устройства с `unit` `C` или `temp_remote` (можно `tsensor=rsensor`); по умолчанию `temp_out`; список — `sh tsensors` |
| `rsensor=<dev>/<значение>` / `rsensor=-` | `temp_remote` — температура другого устройства того же пользователя на брокере DONOFF, например `rsensor=napic/temp_out` |
| `rtimeout=S` | 10–3600 с, по умолчанию 120: без новых значений дольше — `temp_remote` потерян |
| `sh rsensor` | источник и что от него пришло: `rsensor=napic/temp_out, val=21.50, age=4s` (+ `source offline`, `stale`, `source error`) — сверить с самим датчиком |
| `sh termostat`, `sh tls`, `sh tsensor`, `sh tsensors`, `sh temp_remote`, `sh tmatrix` | |

Нагрев: реле включается ниже уровня, выключается от уровня + `tdelta`; охлаждение — наоборот. Нет значения
датчика (`-127`, источник `offline`, нет данных дольше `rtimeout`) — реле выключается, в `out/log` одна
строка на изменение (`E:temp_remote source offline napic/temp_out`, `N:temp_remote ok from ...`).
Пока термостат включён, `r11`/`r10` отвечают `E: R1 by termostat, hotter=0 or cooler=0 first`, а
расписание и `aofs` реле 1 не работают; `lschm=N` выключает термостат, `hotter`/`cooler` — расписание реле 1.
В отличие от прошивки `rsensor` начинает работать сразу, без перезапуска. `temp_remote` публикуется в
`out/sensors/temp_remote` и попадает в `out/meta`. Пример включения:
`rsensor=napic/temp_out;` → `tsensor=temp_remote;` → `dtempl=22;` → `hotter=1;`.

## Термостат в самом устройстве (Tuya ZWT198 и подобные)

Устройство с блоком `thermostat` регулирует нагрев само, по своему датчику. Команды те же, что у термостата
выше, но мост не включает реле, а передаёт устройству режим и уровень:

| Команда | Что уходит в устройство |
|---|---|
| `hotter=1` | `mode`=`on` (heat), `preset`=`manual`, уставка = уровень часа (`dtempl` днём / `ntempl` ночью по `cschm1`, без часов `ctempl`), `deadzone` = `tdelta` |
| `hotter=2` | то же, уровень часа из `tmatrix` |
| `ctempl`, `dtempl`, `ntempl`, `atempl`, `tmatrix`, `tdelta` | как выше; новый уровень уходит в устройство в ту же секунду. Уставка округляется до `step` и ограничивается `min`..`max` |
| `termostat=0`, `hotter=0` | `mode`=`off` один раз |
| `sh tdevice` | что сообщило устройство: `tdevice=mode=heat,set=22.5,dz=0.5,preset=manual,sensor=external` (`?` — ещё не сообщало) |
| `tsensor=<имя>` | по какому датчику регулирует устройство: имя из `sensors` → значение свойства `sensor`; у примера `temp_out` (встроенный), `temp_ext` (выносной), `both`; уходит сразу, пока `hotter` включён — держится. `sh tsensor` — датчик, по которому устройство работает сейчас: пока `hotter` выключен (или `tsensor` не задан), выбор на самом термостате становится `tsensor`. `sh tsensors` — список |
| `cooler=1`, `rsensor` | ошибка: устройство только греет и только по своим датчикам |

Пока `hotter` включён, мост держит устройство в этом состоянии, неподтверждённое значение повторяет раз в минуту.
Изменённое на самом термостате становится настройкой donoff и сохраняется (как с `;`), в `out/log` —
`L:thermostat set on the device: …`: уставка — все уровни (`atempl`; при `hotter=2` и весь `tmatrix`),
гистерезис — `tdelta`, выключение — `hotter=0`. Включение кнопкой термостата при `hotter=0` — снова `hotter`
(какой был до выключения кнопкой, иначе 1): кнопка и `hotter` в панели совпадают. Изменением считается новое значение после того, которое задал
мост; запоздалый отчёт со старым значением сразу после команды моста — нет. Датчик (`tsensor`) при `hotter`
мост возвращает. При `hotter=0` (по умолчанию) мост устройство не
трогает — оно работает, как настроено на его панели. В `out/meta` — `"thermostat":"device"`. Реле у такого
устройства — только `read_only`: нагреватель (`running_state` heat/idle) как `r1`, чтобы карточка в панели была как у
термостата donoff (значок, уставка / гистерезис); `r11`/`r10` ему — ошибка.

```json
"thermostat": {
  "mode": "system_mode", "on": "heat", "off": "off",
  "setpoint": "current_heating_setpoint", "min": 5, "max": 35, "step": 0.5,
  "deadzone": "deadzone_temperature", "deadzone_min": 0.1, "deadzone_max": 10,
  "preset": "preset", "manual": "manual",
  "sensor": "sensor", "sensors": {"temp_out": "internal", "temp_ext": "external", "both": "both"},
  "temps": {"internal": "temp_out", "both": "temp_out", "external": "temp_ext"}
}
```

У ZWT198 температура выносного датчика отдельно не передаётся: `local_temperature` — это температура того
датчика, по которому он регулирует (`internal` и `both` — воздух, `external` — выносной). `temps` говорит,
под каким именем её показывать в каждом режиме: датчики `temp_out` и `temp_ext` читают одно поле, но значение
публикуется только датчик текущего режима; другого нет ни в `out/sensors`, ни в `out/meta` (панель убирает его из
карточки), при смене режима `out/meta` публикуется заново. Так в карточке панели видно, по чему он регулирует.

Пример — `thermzb1` в [packaging/config.example.json](packaging/config.example.json): датчики `temp_out`,
`temp_ext`, `temp_set` (уставка, как её сообщило устройство). Tuya не отвечает на `/get` (`poll` не нужен) и присылает режим и уставку только при изменении.

`deadzone_step` — шаг гистерезиса, к нему округляется `tdelta` (по умолчанию 0.1). Tuya X5H-GB-B
(`_TZE200_2ekuz3dz`, Beok TGR85-ZB, AVATTO ZWT-100-16A) — те же свойства, но уставка 5–60, гистерезис
0.5–9.5 с шагом 0.5: `"deadzone_min": 0.5, "deadzone_max": 9.5, "deadzone_step": 0.5`.

## Профили: одна модель — много устройств

Общее описание модели (датчики, реле, `thermostat`, `type`, `stale`, `group`, `poll`, `get`) кладётся в
`profiles`, устройство ссылается на него `"profile": "<имя>"`. Профиль подставляется при запуске и командой не
меняется (в отличие от шаблона). Что задано у самого устройства, важнее профиля; датчики профиля идут первыми,
собственные датчики устройства — после них.

```json
"profiles": {"x5h": {"type": "thermostat-zigbee", "stale": 120, "group": "therm_json",
  "sensors": [...], "relays": [{"name": "r1", "property": "running_state", "on": "heat", "off": "idle", "read_only": true}],
  "thermostat": {...}}},
"devices": [{"z2m": "0xa4c138ccfdb0f776", "user": "donoff", "dev_id": "thermzb2", "profile": "x5h",
             "sensors": [{"name": "zb_lqi", "fields": ["linkquality"], "key": "lqi"}]}]
```

### Автодобавление

С `"auto": {"user": "donoff"}` мост следит за списком устройств zigbee2mqtt (`zigbee2mqtt/bridge/devices`).
Устройство, модель которого названа в каком-то профиле (`"models"`, модель — как её пишет zigbee2mqtt, например
`X5H-GB-B`, `ZWT198/ZWT100-BH`, `TS011F_plug_1`), а в `devices` его нет, мост заводит сам, сразу после
сопряжения, без перезапуска: `/<user>/<prefix><номер>/`, номер — наименьший свободный (`"prefix": "thermzb"` →
`thermzb2`). Имя запоминается в `<state_dir>/auto.json` (адрес → имя), поэтому после перезапуска оно то же и
сохранённые настройки остаются его. Устройство, удалённое из zigbee2mqtt, мост не удаляет: оно уходит в offline.
Убрать его насовсем — удалить из `auto.json` при остановленном мосте. Устройство неизвестной модели мост не
трогает, только пишет в журнал. Модулю PTVO (`ptvo.switch`) автодобавление не подходит: модель одна на любую
прошивку.

### Датчики из описания устройства (lab240)

Профиль с `"exposes"` берёт список датчиков не из `"sensors"`, а из того, что zigbee2mqtt знает об устройстве
(`exposes` его описания): так одна прошивка, которая сама находит подключённые датчики, обходится одним
профилем на любое их сочетание. Правило — по свойству zigbee2mqtt; если у устройства несколько конечных точек,
zigbee2mqtt пишет `temperature_10`, `temperature_11`, и имя датчика donoff берётся по номеру точки:

```json
"lab240": {
  "models": ["donoff-zds1820", "donoff-zntc4", "donoff-zbmp280", "donoff-zbh1750"],
  "prefixes": {"donoff-zds1820": "zds", "donoff-zntc4": "zntc", "donoff-zbmp280": "zbmp", "donoff-zbh1750": "zbh"},
  "type": "sensor-zigbee", "stale": 180, "group": "zsens_json", "reinterview": true,
  "exposes": [
    {"property": "temperature", "name": "temp_out", "key": "temp", "mult": 100, "unit": "C",
     "endpoints": {"10": "temp_out", "11": "temp_out2", "20": "ntc1", "21": "ntc2", "30": "temp_bmp"}},
    {"property": "pressure", "name": "pressure", "mult": 10, "unit": "hPa"},
    {"property": "humidity", "name": "humidity", "mult": 100, "unit": "%"},
    {"property": "illuminance", "name": "light", "unit": "lx"},
    {"property": "linkquality", "name": "zb_lqi", "key": "lqi"}]
}
```

- `prefixes` — префикс имени для каждой модели профиля (иначе `prefix`).
- Точка, не названная в `endpoints`, получает `name` (`name_<точка>`, если имя занято). `key` — ключ в JSON
  группы для датчика `name`, у остальных ключ — их имя.
- Сменились модель или набор датчиков у уже заведённого устройства (подключили другой датчик) — мост
  пересоздаёт его на ходу: то же имя, если префикс тот же, иначе имя по новому префиксу (старое уходит в
  offline). Имена, которые устройство уже носило, запоминаются по префиксам (`names` в `auto.json`): вернулось
  к прежнему составу — получает прежнее имя (`zntc1` → `zds1` → `zntc1`), а другим устройствам эти имена не
  выдаются. Модель и набор хранятся в `auto.json`.
- `reinterview` — когда устройство объявляет о себе (стартовало), мост просит zigbee2mqtt опросить его заново
  (`bridge/request/device/interview`, не чаще раза в минуту): сам zigbee2mqtt знакомое устройство повторно не
  опрашивает, а модель и точки после перезапуска могли смениться.

Датчики и термостат в одном профиле: плата lab240 с прошивкой [donoff-esp32-zigbee](https://github.com/dmnovikov/donoff-esp32-zigbee)
(модель `donoff-zsens`) публикует найденные датчики и держит термостат с реле, который сама регулирует по любому
из них. Датчики — из `exposes`, к ним добавляются `sensors` профиля, реле и термостат:

```json
"zsens": {
  "models": ["donoff-zsens"], "prefix": "zs",
  "type": "sensor-zigbee", "stale": 180, "group": "zsens_json", "reinterview": true,
  "exposes": [ ...как у lab240... ],
  "sensors": [{"name": "temp_set", "fields": ["occupied_heating_setpoint"], "mult": 100, "unit": "C", "key": "setpoint"}],
  "relays": [{"name": "r1", "property": "running_state", "on": "heat", "off": "idle", "read_only": true}],
  "thermostat": {"mode": "system_mode", "on": "heat", "off": "off", "setpoint": "occupied_heating_setpoint",
    "min": 5, "max": 35, "step": 0.5, "deadzone": "hysteresis", "deadzone_min": 0.1, "deadzone_max": 5,
    "sensor": "sensor",
    "sensors": {"temp_out": "ds1", "temp_out2": "ds2", "ntc1": "ntc1", "ntc2": "ntc2", "temp_bmp": "bmp"}}
}
```

`tsensor=ntc2;` — плата регулирует по ntc2; `hotter=1` — нагрев включён, уставка — уровень часа.

Сохранённые настройки (`tz` и прочие с `;`) теперь хранятся у всех устройств, и у тех, где только датчики.

## Шаблоны: какой датчик передаёт модуль PTVO

Модуль PTVO на NAPI-C передаёт 9 значений (`val1_l1…val9_l1`) того датчика, который NAPI-C опрашивает.
Датчик выбирается вручную в двух местах, одним и тем же именем шаблона:

1. На NAPI-C: `napi-meter-template <имя>` (`contrib/napi-c/`: команда в `/usr/local/sbin`, шаблоны в
   `/etc/napi-meter-template/<имя>.conf` — порт, скорость, адрес и 9 регистров для modlink).
2. В мосту: команда устройству в панели `template=<имя>;` (`;` — сохранить до перезапуска,
   `/var/lib/z2m-donoff/<user>_<dev_id>.json`). `sh template` — текущий и список.

```json
"templates": {
  "jsy1":   {"type": "jsy-zigbee", "group": "jsy_json", "sensors": [{"name": "jsy_voltage", "fields": ["val1_l1"], "div": 100}]},
  "jsy333": {"type": "jsy333-zigbee", "group": "jsy3_json", "sensors": [{"name": "jsy3_ua", "fields": ["val1_l1"], "div": 100}]}
},
"devices": [{"z2m": "0x00124b00292380e2", "user": "donoff", "dev_id": "jsy3zb1", "template": "jsy333",
             "sensors": [{"name": "zb_lqi", "fields": ["linkquality"], "key": "lqi"}]}]
```

Датчики шаблона идут первыми, собственные датчики устройства (`zb_lqi`) — после них. `template` в настройке —
шаблон при первом запуске; сохранённый командой важнее. При смене шаблона прежние значения сбрасываются,
`out/meta` публикуется заново (в нём поле `template`).

## Устройство Modbus RTU

Мост может сам опрашивать устройство Modbus RTU на последовательном порту (RS-485) — без zigbee2mqtt:
вместо `z2m` у устройства пишется `modbus`, регистры становятся полями `"0x0100"` для таблицы датчиков
(32-битное значение — два поля, старшее слово первым). Пример: трёхфазный счётчик JSY-MK-333 на NAPI-C.

```json
{"user": "donoff", "dev_id": "jsy3f1", "type": "jsy333", "stale": 60, "poll": 10, "group": "jsy3_json",
 "modbus": {"port": "/dev/ttyS4", "baud": 9600, "parity": "N", "unit": 1, "blocks": [[256, 34]]},
 "sensors": [
   {"name": "jsy3_ua", "fields": ["0x0100"], "div": 100, "unit": "V"},
   {"name": "jsy3_p", "fields": ["0x0109", "0x010a"], "unit": "W"},
   {"name": "jsy3_e", "fields": ["0x0120", "0x0121"], "div": 100, "unit": "kWh"}]}
```

`modbus`: `port`, `baud` (9600), `parity` N/E/O (8 бит данных, 1 стоп), `unit` 1..247, `function` 3 (holding,
по умолчанию) или 4 (input), `blocks` — диапазоны `[начало, количество]` (до 125 регистров), `timeout_ms` (1000).
Опрос раз в `poll` секунд (по умолчанию `interval`). Нет ответа — значения не обновляются, через `stale`
устройство `offline`, как пропавшее устройство Zigbee. Несколько устройств на одном порту опрашиваются по очереди.
Если все устройства — Modbus, `source` не нужен. Службе нужен доступ к порту: `SupplementaryGroups=dialout`.

## Настройка

`/etc/z2m-donoff/config.json`, пример — [packaging/config.example.json](packaging/config.example.json).

- `source` — брокер zigbee2mqtt, `target` — брокер DONOFF (`server`, `user`, `password_file`).
  `password_file` без пути ищется в `$CREDENTIALS_DIRECTORY` (systemd `LoadCredential`), иначе рядом с настройкой.
- `devices[]` — устройство zigbee2mqtt (`z2m`) → устройство DONOFF (`user`, `dev_id`).
- `sensors[]` — значение из одного или двух полей сообщения zigbee2mqtt (`fields`, два поля — старшее и младшее
  слово 32-битного числа): `value = raw / div`, публикуется с множителем `mult` (по умолчанию `div`).
  `signed` — одно слово как int16. `s_type`, `key`, `unit`, `reg` — как у датчиков donoff2.
  `map` — текстовое значение как число, например `{"heat": 1, "idle": 0}` (одно поле).
- `relays[]` — реле `r1`, `r2`, ... по порядку: свойство zigbee2mqtt (`property`, обычно `state`) и его значения
  `on`/`off` (по умолчанию `ON`/`OFF`).
- `thermostat` — устройство само термостат, см. «Термостат в самом устройстве».
- `profile` — общее описание модели из `profiles`, см. «Профили».
- `auto` — заводить устройства известных моделей самому, см. «Автодобавление».
- `state_dir` — где хранить сохранённые настройки (расписания), по умолчанию `/var/lib/z2m-donoff`.
- `poll` — раз в сколько секунд просить устройство прислать состояние (`/get`); нужно устройствам, которые
  шлют данные только при изменении (розетки). `get` — какие свойства просить, по умолчанию свойства реле.
  Пропавшее устройство мост спрашивает раз в 5 минут. Чтобы мост сразу узнавал о пропаже, включите в
  zigbee2mqtt `availability: enabled: true`; без этого он ждёт `stale` секунд.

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

## Лицензия

MIT, см. [LICENSE](LICENSE).
