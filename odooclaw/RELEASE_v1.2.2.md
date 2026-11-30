# OdooClaw 1.2.2

Fecha: 2026-11-30.

Cuatro herramientas genéricas nuevas, en la línea de dev_view: el modelo pasa parámetros y el motor construye un módulo propio, lo propone al ledger y lo aplica si se pide.

- `dev_report`: modelo, título, columnas, dominio y orientación. Genera el QWeb PDF, su acción y el menú opcional, validando que cada columna existe.
- `dev_automation`: disparador create o write, campos vigilados, condición por dominio y acción (escribir un campo, publicar un mensaje o crear una actividad). Python del módulo, sin eval y sin sudo, con guarda para no reentrar.
- `dev_acl`: modelo, grupo, permisos de lectura, escritura, creación y borrado, y regla de registro por dominio.
- `dev_import`: CSV con mapeo de columnas, en modo crear, actualizar o ambos por clave, como hook de instalación, con savepoint por fila e informe en el log.

Corrección incluida: los módulos generados se proponen con la clave que el ledger lee (`module`), no `name`.

Verificación: build, vet y toda la suite Go en verde; 20 funciones de test y 32 subtests para las cuatro herramientas.
