# О чем документ
Реестр id всех сущностей, которым нужен идентификатор в конфигах, коде и сейве. Названия для игрока - в [[game-design]], структура состояния - в [[save-structure]]. Новую сущность сначала записываем сюда, потом в код.
Статус: [Зафиксировано] (утверждено в задаче 6).

## Правила
- id на английском, `snake_case`, только `a-z`, цифры и `_`.
- id не зависит от названия для игрока: переименование в [[game-design]] меняет только текст, id остаётся.
- id уникален внутри своей категории, не переиспользуется после удаления сущности.
- Отображаемые имена хранятся в локализации по ключу `<категория>.<id>`, а не в конфигах логики.
- Статические id (ресурсы, здания, юниты и т. д.) задаются в конфигах. Динамические (игроки, поселения, марши) имеют вид `<префикс><число>`, например `p1`, `s1`.

## Ресурсы
| id          | Название       | Категория склада    | Сейчас в коде          |
| ----------- | -------------- | ------------------- | ---------------------- |
| `concrete`  | Concrete       | непродовольственный | `wood`                 |
| `plastic`   | Plastic        | непродовольственный | `stone`                |
| `metal`     | Metal          | непродовольственный | `iron`                 |
| `food`      | Food           | продовольственный   | `food` (без изменений) |

## Здания
| id                 | Название                | Аналог в TK            | Сейчас в коде           | примечание                                                                                                             |
| ------------------ | ----------------------- | ---------------------- | ----------------------- | ---------------------------------------------------------------------------------------------------------------------- |
| `rubble_crusher`   | Rubble Crusher          | Лесоруб (woodcutter)   | `sawmill`               |                                                                                                                        |
| `plastic_recycler` | Plastic Recycler        | Глиняный карьер        | нет (было `mine:stone`) |                                                                                                                        |
| `scrapyard`        | Scrapyard               | Железный рудник        | нет (было `mine:iron`)  |                                                                                                                        |
| `greenhouse`       | Greenhouse              | Ферма                  | `farm`                  |                                                                                                                        |
| `hq`               | HQ                      | Главное здание         | `main`                  |                                                                                                                        |
| `barracks`         | Barracks                | Казарма                | `barracks`              |                                                                                                                        |
| `motor_depot`      | Motor Depot             | Конюшня                | нет                     |                                                                                                                        |
| `workshop`         | Workshop                | Мастерская             | нет                     |                                                                                                                        |
| `barricade`        | Barricade               | Стены                  | нет                     |                                                                                                                        |
| `food_store`       | Food Store              | Амбар                  | `granary`               |                                                                                                                        |
| `warehouse`        | Warehouse               | Склад                  | `warehouse`             |                                                                                                                        |
| `trading_post`     | Trading Post            | Рынок                  | нет                     |                                                                                                                        |
| `relay_tower`      | Relay Tower             | Сокровищница           | нет                     |                                                                                                                        |
| `central_kitchen`  | Central Kitchen         | Мельница и Пекарня     | нет                     |                                                                                                                        |
| `polymer_plant`    | Polymer Plant           | Кирпичный завод        | нет                     |                                                                                                                        |
| `concrete_plant`   | Concrete Plant          | Лесопилка (sawmill)    | нет                     |                                                                                                                        |
| `foundry`          | Foundry                 | Iron Foundry           | нет                     |                                                                                                                        |

## Юниты Commonwealth
| id           | Название   | Аналог в TK                   | Сейчас в коде |
| ------------ | ---------- | ----------------------------- | ------------- |
| `militia`    | Militia    | Дубинщик                      | `infantry`    |
| `guard`      | Guard      | Фаланга                       | нет           |
| `rifleman`   | Rifleman   | Топорщик / Империанец         | нет           |
| `tracker`    | Tracker    | Скаут                         | нет           |
| `biker`      | Biker      | Тевтонская / Эдуйская конница | нет           |
| `truck`      | Truck      | Таран                         | нет           |
| `demolisher` | Demolisher | Катапульта                    | нет           |

## Юниты Marauders
| id            | Название    | Аналог                   |
| ------------- | ----------- | ------------------------ |
| `raider`      | Raider      | Крыса                    |
| `poacher`     | Poacher     | Копьеносец               |
| `brute`       | Brute       | Империанец               |
| `rider`       | Rider       | Едуан / лёгкая кавалерия |
| `gang_leader` | Gang Leader | Тяжёлая кавалерия        |

## Фракции
| id             | Название     | Статус             |
| -------------- | ------------ | ------------------ |
| `commonwealth` | Commonwealth | альфа              |
| `enclave`      | Enclave      | [Будущее]          |
| `mercenaries`  | Mercenaries  | [Будущее]          |
| `marauders`    | Marauders    | нейтральная, альфа |

## Типы клеток карты
Клетки адресуются координатами (x, y), собственного id не имеют (static, см. [[save-structure]], map cell).
| id                    | Название                                |
| --------------------- | --------------------------------------- |
| `settleable`          | заселяемая клетка                       |
| `outpost`             | Outpost                                 |
| `radar_base`          | Radar Base (площадка Satellite Station) |
| `wasteland`           | незаселяемая пустошь вокруг Radar Base  |
| `marauder_camp`       | Marauder Camp                           |
| `marauder_settlement` | Marauder Settlement                     |

Тип Outpost задаётся ресурсом из таблицы «Ресурсы» и размером бонуса, отдельных id не требуется. Раскладка ресурсных полей клетки: `layout_<concrete>_<plastic>_<metal>_<food>`, например `layout_4_4_4_6`.

## Radar Base (площадки Satellite Station)
| id | Координаты |
| --- | --- |
| `radar_center` | (0, 0) |
| `radar_px_py` | (35, 35) |
| `radar_px_ny` | (35, -35) |
| `radar_nx_py` | (-35, 35) |
| `radar_nx_ny` | (-35, -35) |

## Hero: слоты и предметы
Слоты: `weapon`, `back`, `armor`, `headset`, `gadget`, `transport`, `consumable`.
| Слот | Tier 1 | Tier 2 | Tier 3 |
| --- | --- | --- | --- |
| `weapon` | `weapon_pistol` | `weapon_carbine` | `weapon_assault_rifle` |
| `back` | `back_pack` | `back_combat_pack` | `back_frame_pack` |
| `armor` | `armor_leather_jacket` | `armor_vest` | `armor_riot` |
| `headset` | `headset_earphones` | `headset_tactical` | `headset_helmet` |
| `gadget` | `gadget_compass` | `gadget_navigator` | `gadget_tablet` |
| `transport` | `transport_mountain_bike` | `transport_dirt_bike` | `transport_offroader` |
| `consumable` | `consumable_bandage` | `consumable_painkiller` | `consumable_medkit` |

Примечание: в базовой версии будет минимум предметов. А в дальнейшем, будут варианции как в travian kingdoms
## Валюты и особые предметы
| id | Название |
| --- | --- |
| `token` | Token |
| `cash` | Cash |
| `memory_chip` | Memory Chips (очки победы альянса) |

## Роли альянса
Названия по лору утверждены. id от названий не зависят.
| id | Название |
| --- | --- |
| `alliance_leader` | Leader (аналог короля) |
| `alliance_member` | Mayor (аналог губернатора) |
| `alliance_duke` | Duke, название позже ([Будущее]) |

## Статусы и типы
| Категория | id |
| --- | --- |
| Тип марша | `attack`, `raid` (есть в коде); `reinforce`, `scout`, `return` (будущее) |
| Статус поселения | `hunger` |
| Стадия поселения | `settlement`, `city` (флаг в сейве, не отдельная сущность) |
| Механики TK | `expedition` (приключения), `dues` (дань), `reputation` (очки культуры) |

## Динамические сущности (экземпляры в состоянии)
| Сущность | Префикс | Пример | Сейчас в коде |
| --- | --- | --- | --- |
| Игрок | `p` | `p1` | `p` |
| Поселение | `s` | `s1` | `v` (`v1` в тестах) |
| Марш | `m` | `m1` | `m` |
| Marauder Camp | `c` | `c1` | `c` |
| Marauder Settlement | `ms` | `ms1` | нет |
| Outpost | `o` | `o1` | нет |
| Alliance | `a` | `a1` | нет |
| Hero | `h` | `h1` | нет |
| Событие планировщика | `e` | `e1` | нет |
| Отчёт о бое | `b` | `b1` | нет |

Столица - это не отдельная сущность, а флаг поселения (как «Город»).
