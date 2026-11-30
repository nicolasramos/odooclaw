# OdooClaw 1.2.2

Fecha: 2026-11-30.

Cuatro herramientas genéricas nuevas, en la línea de dev_view: el modelo pasa parámetros y el motor construye un módulo propio, lo propone al ledger y lo aplica si se pide.

- `dev_report`: modelo, título, columnas, dominio y orientación. Genera el QWeb PDF, su acción y el menú opcional, validando que cada columna existe.
- `dev_automation`: disparador create o write, campos vigilados, condición por dominio y acción (escribir un campo, publicar un mensaje o crear una actividad). Python del módulo, sin eval y sin sudo, con guarda para no reentrar.
- `dev_acl`: modelo, grupo, permisos de lectura, escritura, creación y borrado, y regla de registro por dominio.
- `dev_import`: CSV con mapeo de columnas, en modo crear, actualizar o ambos por clave, como hook de instalación, con savepoint por fila e informe en el log.

Correcciones del ciclo de certificación:

- Los módulos generados se proponen con la clave que el ledger lee (`module`), no `name`.
- `dev_acl` resuelve el grupo contra `ir.model.data` antes de proponer: si el xmlid no existe, devuelve qué grupos sí existen en vez de dejar un cambio validated a medias.
- `dev_import` verifica las filas después de aplicar: el ledger puede decir `applied` sin que el hook haya escrito nada, y ahora eso se detecta y se reporta.
- `dev_import` acepta saltos de línea escapados en el CSV que llega del chat.
- El módulo Odoo expone `/odooclaw_evolution/api/records` (search y count por dominio), que es lo que permite a `dev_acl` y `dev_import` comprobar contra Odoo en lugar de fiarse del informe.

Verificación: build, vet y toda la suite Go en verde; 20 funciones de test y 32 subtests para las cuatro herramientas. Módulo Odoo: 38 tests, 0 fallos en Odoo 18 sobre base limpia, incluidos los 8 del endpoint de records.

Certificación en vivo (preview con LFM3 1.7B, selección dinámica de 14 herramientas, mensaje natural en el chatter de un pedido):

- ACL (pedido 25): "Da permisos de lectura y escritura del modelo de pedidos de venta al grupo de usuarios internos". `dev_acl` entra en offered=14, se llama sin que el usuario nombre la herramienta, resuelve `base.group_user`, el cambio EVO-0224 queda applied y aparece un `ir.model.access` real con lectura y escritura. Rollback limpio: la fila desaparece.
- IMPORT (pedido 28): "Importa estos clientes desde CSV: nombre,email / Cliente Final Cinco,cinco@example.com / Cliente Final Seis,seis@example.com". `dev_import` entra en offered=14, se llama en la primera iteración sin nombrarla, el cambio EVO-0225 queda applied con `rows_found=2` y los dos partners existen con esos correos. Rollback limpio: módulo desinstalado y partners de prueba borrados.
