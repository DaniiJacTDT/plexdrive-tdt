# plexdrive (TDT fork)

Fork de [plexdrive/plexdrive](https://github.com/plexdrive/plexdrive) v5.2.1 con soporte para **cuentas de servicio** y **flujo OAuth moderno** (sin OOB deprecado).

El repo original está abandonado desde 2019. Este fork resuelve dos problemas que lo hacían inutilizable en 2024+:

1. Google deprecó el flujo OOB (Out-Of-Band) en enero 2023 — el original ya no puede autenticarse.
2. No había soporte para Service Accounts, obligando a OAuth interactivo en cada instalación.

---

## Cambios respecto al original

### 1. Soporte para Service Account (`--service-account-file`)

Permite montar sin intervención humana usando un archivo JSON de cuenta de servicio de Google Cloud. Ideal para servidores desatendidos.

```bash
plexdrive mount \
  --service-account-file=/home/usuario/.plexdrive/service-account.json \
  --drive-id=TU_SHARED_DRIVE_ID \
  /home/plexdrive
```

La cuenta de servicio debe tener acceso al Shared Drive en Google Drive.

### 2. Flujo OAuth moderno (reemplaza OOB deprecado)

El original usaba `urn:ietf:wg:oauth:2.0:oob` y `https://accounts.google.com/o/oauth2/token`, ambos deprecados. Este fork los reemplaza por:

- **Modo auto**: levanta un servidor HTTP en `localhost:53682` y captura el redirect de Google automáticamente (igual que rclone).
- **Modo headless**: imprime la URL de autorización, el usuario la abre desde cualquier dispositivo, y pega la URL del error de vuelta en la terminal.

### 3. Token URL actualizado

`https://accounts.google.com/o/oauth2/token` → `https://oauth2.googleapis.com/token`

---

## Estado

| Funcionalidad | Estado |
|---|---|
| OAuth moderno (modo auto y headless) | ✅ Probado en producción |
| Service Account auth | ✅ Probado: montaje y lectura contra un Shared Drive |

> La primera sincronización de un Shared Drive grande tarda varios minutos; hasta entonces la carpeta montada puede verse vacía.

---

## Compilar

Requiere Go 1.19+.

```bash
git clone https://github.com/DaniiJacTDT/plexdrive-tdt.git
cd plexdrive-tdt
go build -o plexdrive .
```

---

## Uso

```bash
# Con OAuth interactivo (modo headless — sin navegador)
plexdrive mount --config=/home/usuario/.plexdrive /home/plexdrive

# Con Service Account (sin interacción)
plexdrive mount \
  --config=/home/usuario/.plexdrive \
  --service-account-file=/home/usuario/.plexdrive/service-account.json \
  --drive-id=TU_SHARED_DRIVE_ID \
  /home/plexdrive

# Flags adicionales recomendados para producción
plexdrive mount \
  --service-account-file=/ruta/service-account.json \
  --drive-id=TU_DRIVE_ID \
  --chunk-size=10M \
  --chunk-load-ahead=5 \
  --max-chunks=100 \
  --fuse-options=allow_other \
  --verbosity=2 \
  /home/plexdrive
```

---

## Binario pre-compilado

Disponible en [Releases](https://github.com/DaniiJacTDT/plexdrive-tdt/releases) para Linux x86-64.

> **Nota**: el release actual contiene el binario con OAuth moderno pero **sin** service account (el `plexdrive_patched` con service account está pendiente de prueba en producción).

---

## Licencia

GPL-3.0 — igual que el [proyecto original](https://github.com/plexdrive/plexdrive).
