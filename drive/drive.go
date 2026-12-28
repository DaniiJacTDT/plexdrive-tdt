package drive

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"sync"
	"syscall"
	"time"

	. "github.com/claudetech/loggo/default"
	"github.com/plexdrive/plexdrive/config"
	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"
	gdrive "google.golang.org/api/drive/v3"
	"google.golang.org/api/googleapi"
	"google.golang.org/api/option"
)

// fields are the fields that should be returned by the Google Drive API
const fields = "id, name, mimeType, modifiedTime, md5Checksum, size, headRevisionId, explicitlyTrashed, parents, capabilities/canTrash, shortcutDetails"

// folderMimeType is the mime type of a Google Drive folder
const folderMimeType = "application/vnd.google-apps.folder"

// shortcutMimeType is the mime type of a Google Drive shortcut
const shortcutMimeType = "application/vnd.google-apps.shortcut"

// Client holds the Google Drive API connection(s)
type Client struct {
	cache           *Cache
	context         context.Context
	token           *oauth2.Token
	config          *oauth2.Config
	rootNodeID      string
	driveID         string
	changesChecking bool
	lock            sync.Mutex
	ChangedObjects  chan []*APIObject
	NotifyFsChanges bool
	tokenSource     oauth2.TokenSource // set when using service account auth
}

// NewClient creates a new Google Drive client
func NewClient(config *config.Config, cache *Cache, refreshInterval time.Duration, rootNodeID string, driveID string) (*Client, error) {
	client := Client{
		cache:   cache,
		context: context.Background(),
		config: &oauth2.Config{
			ClientID:     config.ClientID,
			ClientSecret: config.ClientSecret,
			Endpoint: oauth2.Endpoint{
				AuthURL:  "https://accounts.google.com/o/oauth2/auth",
				TokenURL: "https://oauth2.googleapis.com/token",
			},
			// RedirectURL asignado dinamicamente en getTokenFromWeb
			Scopes:      []string{gdrive.DriveScope},
		},
		rootNodeID:     rootNodeID,
		driveID:        driveID,
		ChangedObjects: make(chan []*APIObject, 1),
	}

	if "" == client.rootNodeID {
		client.rootNodeID = "root"
	}
	if "" != client.driveID && client.rootNodeID == "root" {
		client.rootNodeID = client.driveID
	}

	if config.ServiceAccountFile != "" {
		Log.Infof("Using service account: %s", config.ServiceAccountFile)
		ts, err := newServiceAccountTokenSource(config.ServiceAccountFile)
		if err != nil {
			return nil, err
		}
		client.tokenSource = ts
	} else {
		if err := client.authorize(); nil != err {
			return nil, err
		}
	}

	go client.startWatchChanges(refreshInterval)

	return &client, nil
}

func (d *Client) startWatchChanges(refreshInterval time.Duration) {
	d.checkChanges(true)
	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, syscall.SIGHUP, syscall.SIGINT, syscall.SIGTERM)
	for {
		select {
		case sig := <-sigChan:
			if sig != syscall.SIGHUP {
				close(d.ChangedObjects)
				return
			}
			d.checkChanges(false)
		case <-time.After(refreshInterval):
			d.checkChanges(false)
		}
	}
}

func (d *Client) checkChanges(firstCheck bool) {
	d.lock.Lock()
	if d.changesChecking {
		return
	}
	d.changesChecking = true
	d.lock.Unlock()
	defer func() {
		d.lock.Lock()
		d.changesChecking = false
		d.lock.Unlock()
	}()

	Log.Debugf("Checking for changes")

	client, err := d.getClient()
	if nil != err {
		Log.Debugf("%v", err)
		Log.Warningf("Could not get Google Drive client to watch for changes")
		return
	}

	// get the last token
	pageToken, err := d.cache.GetStartPageToken()
	if nil != err {
		pageToken = "1"
		Log.Info("No last change id found, starting from beginning...")
	} else {
		Log.Debugf("Last change id found, continuing getting changes (%v)", pageToken)
	}

	if firstCheck {
		Log.Infof("First cache build process started...")
	}

	deletedItems := 0
	updatedItems := 0
	processedItems := 0
	for {
		query := client.Changes.
			List(pageToken).
			Fields(googleapi.Field(fmt.Sprintf("nextPageToken, newStartPageToken, changes(changeType, removed, fileId, file(%v))", fields))).
			PageSize(1000).
			SupportsAllDrives(true).
			IncludeItemsFromAllDrives(true).
			IncludeCorpusRemovals(true)

		if d.driveID != "" {
			query = query.DriveId(d.driveID)
		}

		results, err := query.Do()
		if nil != err {
			Log.Debugf("%v", err)
			Log.Warningf("Could not get changes")
			break
		}

		objects := make([]*APIObject, 0)
		for _, change := range results.Changes {
			Log.Tracef("Change %v", change)
			// ignore changes for changeType drive
			if change.ChangeType != "file" {
				Log.Warningf("Ignoring change type %v", change.ChangeType)
				continue
			}

			if change.Removed || (nil != change.File && change.File.ExplicitlyTrashed) {
				if err := d.cache.DeleteObject(change.FileId); nil != err {
					Log.Tracef("%v", err)
				}
				deletedItems++
			} else {
				object, err := d.mapFileToObject(change.File)
				if nil != err {
					Log.Debugf("%v", err)
					Log.Warningf("Could not map Google Drive file %v (%v) to object", change.File.Id, change.File.Name)
				} else {
					objects = append(objects, object)
					updatedItems++
				}
			}

			processedItems++
		}
		if err := d.cache.BatchUpdateObjects(objects); nil != err {
			Log.Warningf("%v", err)
			return
		}

		if processedItems > 0 {
			Log.Infof("Processed %v items / deleted %v items / updated %v items",
				processedItems, deletedItems, updatedItems)
		}

		if !firstCheck && d.NotifyFsChanges && len(objects) > 0 {
			// Notify FUSE about changed nodes
			d.ChangedObjects <- objects
		}

		if "" != results.NextPageToken {
			pageToken = results.NextPageToken
			d.cache.StoreStartPageToken(pageToken)
		} else {
			if pageToken != results.NewStartPageToken {
				pageToken = results.NewStartPageToken
				d.cache.StoreStartPageToken(pageToken)
			} else {
				Log.Debugf("No changes")
			}
			break
		}
	}

	if firstCheck {
		Log.Infof("First cache build process finished!")
	}
}


// newServiceAccountTokenSource creates an OAuth2 TokenSource from a service account JSON key file.
// Use this for unattended installations — no interactive OAuth needed.
// The service account must have been granted access to the target Shared Drive.
func newServiceAccountTokenSource(keyFile string) (oauth2.TokenSource, error) {
	jsonKey, err := os.ReadFile(keyFile)
	if err != nil {
		return nil, fmt.Errorf("Could not read service account file %q: %v", keyFile, err)
	}
	creds, err := google.CredentialsFromJSON(context.Background(), jsonKey, gdrive.DriveScope)
	if err != nil {
		return nil, fmt.Errorf("Invalid service account credentials in %q: %v", keyFile, err)
	}
	return creds.TokenSource, nil
}

func (d *Client) authorize() error {
	Log.Debugf("Authorizing against Google Drive API")

	token, err := d.cache.LoadToken()
	if nil != err {
		Log.Debugf("Token could not be found, fetching new one")

		t, err := getTokenFromWeb(d.config)
		if nil != err {
			return err
		}
		token = t
		if err := d.cache.StoreToken(token); nil != err {
			return err
		}
	}

	d.token = token
	return nil
}

// getTokenFromWeb obtiene un token OAuth con soporte para servidores con y sin navegador.
//
// Reemplaza el flujo OOB (Out-Of-Band) que Google depreco en enero 2023.
//
// Modo auto (servidor con navegador o SSH tunnel):
//   Levanta un servidor HTTP en localhost:53682, espera el redirect de Google.
//
// Modo headless (sin navegador, sin SSH - igual que rclone con opcion N):
//   Imprime la URL, el usuario autoriza desde cualquier dispositivo,
//   y pega la URL del error de vuelta en la terminal.
func getTokenFromWeb(config *oauth2.Config) (*oauth2.Token, error) {
	const redirectPort = 53682
	const redirectURL  = "http://localhost:53682"

	config.RedirectURL = redirectURL

	// Estado aleatorio para proteccion CSRF
	state := fmt.Sprintf("plexdrive-%d", time.Now().UnixNano())

	// Generar URL de autorizacion con refresh_token de larga duracion
	authURL := config.AuthCodeURL(state, oauth2.AccessTypeOffline)

	// Preguntar al usuario que modo usar
	fmt.Println("")
	fmt.Println("=================================================================")
	fmt.Println("  PLEXDRIVE - AUTENTICACION CON GOOGLE")
	fmt.Println("=================================================================")
	fmt.Println("")
	fmt.Println("  Este servidor tiene navegador web disponible?")
	fmt.Println("")
	fmt.Println("  Y - El servidor tiene navegador, O usaras SSH tunnel:")
	fmt.Println("      ssh -L 53682:localhost:53682 usuario@<IP-SERVIDOR>")
	fmt.Println("")
	fmt.Println("  N - Headless: autorizaras desde tu PC copiando una URL")
	fmt.Println("")
	fmt.Print("  Usar navegador local o SSH tunnel? (Y/n): ")

	var answer string
	fmt.Scanln(&answer)

	if answer == "n" || answer == "N" {
		return getTokenHeadless(config, authURL, state)
	}
	return getTokenWithLocalServer(config, authURL, state, redirectPort)
}

// getTokenWithLocalServer levanta un servidor HTTP en localhost:53682,
// espera que Google redirija con el codigo, y obtiene el token OAuth.
func getTokenWithLocalServer(config *oauth2.Config, authURL, state string, port int) (*oauth2.Token, error) {
	codeChan := make(chan string, 1)
	errChan  := make(chan error, 1)

	mux := http.NewServeMux()
	srv := &http.Server{Addr: fmt.Sprintf(":%d", port), Handler: mux}

	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()

		// Verificar proteccion CSRF
		if q.Get("state") != state {
			http.Error(w, "State mismatch", http.StatusBadRequest)
			errChan <- fmt.Errorf("state mismatch: posible ataque CSRF")
			return
		}

		// Verificar error de Google (ej: usuario cancelo)
		if errParam := q.Get("error"); errParam != "" {
			fmt.Fprintf(w, "<html><body><p>Error: %s - Cierra esta ventana.</p></body></html>", errParam)
			errChan <- fmt.Errorf("Google retorno error: %s", errParam)
			return
		}

		code := q.Get("code")
		if code == "" {
			http.Error(w, "Sin codigo de autorizacion", http.StatusBadRequest)
			errChan <- fmt.Errorf("Google no envio codigo de autorizacion")
			return
		}

		// Pagina de exito para el navegador
		fmt.Fprintf(w, "<html><body><h2>PlexDrive autorizado</h2><p>Puedes cerrar esta ventana.</p></body></html>")
		codeChan <- code
	})

	// Iniciar servidor HTTP en background
	go func() {
		if err := srv.ListenAndServe(); err != http.ErrServerClosed {
			errChan <- fmt.Errorf("error en servidor HTTP local: %v", err)
		}
	}()

	fmt.Println("")
	fmt.Println("  Abre este URL en tu navegador:")
	fmt.Println("")
	fmt.Println("  " + authURL)
	fmt.Println("")

	// Intentar abrir el navegador automaticamente
	for _, cmd := range []string{"xdg-open", "open", "start"} {
		if err := exec.Command(cmd, authURL).Start(); err == nil {
			fmt.Println("  Navegador abierto automaticamente.")
			break
		}
	}

	fmt.Println("  Esperando autorizacion (timeout: 5 minutos)...")
	fmt.Println("")

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	var authCode string
	select {
	case authCode = <-codeChan:
		Log.Debugf("Codigo de autorizacion recibido")
	case err := <-errChan:
		srv.Shutdown(context.Background())
		return nil, err
	case <-ctx.Done():
		srv.Shutdown(context.Background())
		return nil, fmt.Errorf("timeout: no se completo la autorizacion en 5 minutos")
	}

	srv.Shutdown(context.Background())

	tok, err := config.Exchange(context.Background(), authCode)
	if err != nil {
		return nil, fmt.Errorf("error al intercambiar codigo por token: %v", err)
	}

	fmt.Println("  Autenticacion exitosa. Iniciando PlexDrive...")
	fmt.Println("")
	return tok, nil
}

// getTokenHeadless implementa el modo sin navegador local (como rclone con opcion N).
//
// El usuario abre la URL en cualquier dispositivo con navegador.
// Google intenta redirigir a localhost:53682 del servidor - falla (connection refused).
// El codigo de auth queda visible en la barra de URL del navegador:
//   http://localhost:53682/?code=4/0AX4...&state=plexdrive-...
// El usuario copia esa URL completa y la pega en la terminal.
func getTokenHeadless(config *oauth2.Config, authURL, state string) (*oauth2.Token, error) {
	fmt.Println("")
	fmt.Println("  MODO HEADLESS - Sigue estos pasos:")
	fmt.Println("")
	fmt.Println("  1. Abre este URL en tu PC, tablet o telefono:")
	fmt.Println("")
	fmt.Println("     " + authURL)
	fmt.Println("")
	fmt.Println("  2. Inicia sesion y autoriza el acceso a Google Drive.")
	fmt.Println("")
	fmt.Println("  3. El navegador mostrara un error de conexion. Eso es NORMAL.")
	fmt.Println("")
	fmt.Println("  4. Copia la URL COMPLETA de la barra del navegador.")
	fmt.Println("     Empieza con: http://localhost:53682/?state=...")
	fmt.Println("")
	fmt.Print("  Pega la URL aqui y presiona Enter: ")

	var pastedURL string
	fmt.Scanln(&pastedURL)

	if pastedURL == "" {
		return nil, fmt.Errorf("no se ingreso ninguna URL")
	}

	parsed, err := url.Parse(pastedURL)
	if err != nil {
		return nil, fmt.Errorf("URL invalida: %v", err)
	}

	q := parsed.Query()

	if gotState := q.Get("state"); gotState != state {
		return nil, fmt.Errorf("state mismatch: esperado %q, recibido %q", state, gotState)
	}

	if errParam := q.Get("error"); errParam != "" {
		return nil, fmt.Errorf("Google retorno error: %s", errParam)
	}

	code := q.Get("code")
	if code == "" {
		return nil, fmt.Errorf("No se encontro codigo en la URL pegada")
	}

	tok, err := config.Exchange(context.Background(), code)
	if err != nil {
		return nil, fmt.Errorf("error al intercambiar codigo por token: %v", err)
	}

	fmt.Println("  Autenticacion exitosa.")
	fmt.Println("")
	return tok, nil
}


// getClient gets a new Google Drive client
func (d *Client) getClient() (*gdrive.Service, error) {
	if d.tokenSource != nil {
		return gdrive.NewService(d.context, option.WithTokenSource(d.tokenSource))
	}
	return gdrive.NewService(d.context, option.WithHTTPClient(d.config.Client(d.context, d.token)))
}

// GetNativeClient gets a native http client
func (d *Client) GetNativeClient() *http.Client {
	if d.tokenSource != nil {
		return oauth2.NewClient(d.context, d.tokenSource)
	}
	return oauth2.NewClient(d.context, d.config.TokenSource(d.context, d.token))
}

// GetFileById gets a Google Drive file by its id
func (d *Client) GetFileById(id string) (*gdrive.File, error) {
	client, err := d.getClient()
	if nil != err {
		Log.Debugf("%v", err)
		return nil, fmt.Errorf("Could not get Google Drive client")
	}

	file, err := client.Files.
		Get(id).
		Fields(fields).
		SupportsAllDrives(true).
		Do()
	if nil != err {
		Log.Debugf("%v", err)
		return nil, fmt.Errorf("Could not get object %v from API", id)
	}

	// getting file size
	if 0 == file.Size && folderMimeType != file.MimeType && shortcutMimeType != file.MimeType {
		res, err := client.Files.Get(id).SupportsAllDrives(true).Download()
		if nil != err {
			Log.Debugf("%v", err)
			return nil, fmt.Errorf("Could not get file size for object %v", id)
		}
		file.Size = res.ContentLength
	}

	return file, nil
}

// GetRoot gets the root node directly from the API
func (d *Client) GetRoot() (*APIObject, error) {
	Log.Debugf("Getting root from API")

	// Shared Drive: driveID is a Drive-level ID, not a File ID.
	// files.get() returns 404 for Drive IDs — create a virtual root instead.
	// Files at the top of a Shared Drive have parents = [driveID], so
	// GetObjectsByParent(driveID) still resolves correctly from cache.
	if d.driveID != "" && d.rootNodeID == d.driveID {
		root := &APIObject{
			ObjectID:     d.driveID,
			Name:         "Shared Drive",
			IsDir:        true,
			LastModified: time.Now(),
			Parents:      []string{},
		}
		if err := d.cache.UpdateObject(root); nil != err {
			return root, fmt.Errorf("Failed to cache root node: %v", err)
		}
		return root, nil
	}

	file, err := d.GetFileById(d.rootNodeID)
	if err != nil {
		return nil, err
	}

	if file.MimeType != folderMimeType {
		return nil, fmt.Errorf("Root node %v is not a folder (%v)", file.Id, file.MimeType)
	}

	root, err := d.mapFileToObject(file)
	if nil != err {
		return nil, err
	}
	if err := d.cache.UpdateObject(root); nil != err {
		return root, fmt.Errorf("Failed to cache root node: %v", err)
	}
	return root, nil
}

// GetObject gets an object by id
func (d *Client) GetObject(id string) (*APIObject, error) {
	return d.cache.GetObject(id)
}

// GetObjectsByParent get all objects under parent id
func (d *Client) GetObjectsByParent(parent string) ([]*APIObject, error) {
	return d.cache.GetObjectsByParent(parent)
}

// GetObjectByParentAndName finds a child element by name and its parent id
func (d *Client) GetObjectByParentAndName(parent, name string) (*APIObject, error) {
	return d.cache.GetObjectByParentAndName(parent, name)
}

// Remove removes file from Google Drive
func (d *Client) Remove(object *APIObject, parent string) error {
	client, err := d.getClient()
	if nil != err {
		Log.Debugf("%v", err)
		return fmt.Errorf("Could not get Google Drive client")
	}

	if err := d.cache.DeleteObject(object.ObjectID); nil != err {
		Log.Debugf("%v", err)
		return fmt.Errorf("Could not delete object %v (%v) from cache", object.ObjectID, object.Name)
	}

	go func() {
		if object.CanTrash {
			if _, err := client.Files.Update(object.ObjectID, &gdrive.File{Trashed: true}).SupportsAllDrives(true).Do(); nil != err {
				Log.Debugf("%v", err)
				Log.Warningf("Could not delete object %v (%v) from API", object.ObjectID, object.Name)
				d.cache.UpdateObject(object)
			}
		} else {
			if _, err := client.Files.Update(object.ObjectID, nil).RemoveParents(parent).SupportsAllDrives(true).Do(); nil != err {
				Log.Debugf("%v", err)
				Log.Warningf("Could not unsubscribe object %v (%v) from API", object.ObjectID, object.Name)
				d.cache.UpdateObject(object)
			}
		}
	}()

	return nil
}

// Mkdir creates a new directory in Google Drive
func (d *Client) Mkdir(parent string, Name string) (*APIObject, error) {
	client, err := d.getClient()
	if nil != err {
		Log.Debugf("%v", err)
		return nil, fmt.Errorf("Could not get Google Drive client")
	}

	created, err := client.Files.Create(&gdrive.File{Name: Name, Parents: []string{parent}, MimeType: folderMimeType}).SupportsAllDrives(true).Do()
	if nil != err {
		Log.Debugf("%v", err)
		return nil, fmt.Errorf("Could not create object(%v) from API", Name)
	}

	file, err := client.Files.Get(created.Id).Fields(googleapi.Field(fields)).SupportsAllDrives(true).Do()
	if nil != err {
		Log.Debugf("%v", err)
		return nil, fmt.Errorf("Could not get object fields %v from API", created.Id)
	}

	Obj, err := d.mapFileToObject(file)
	if nil != err {
		Log.Debugf("%v", err)
		return nil, fmt.Errorf("Could not map file to object %v (%v)", file.Id, file.Name)
	}

	if err := d.cache.UpdateObject(Obj); nil != err {
		Log.Debugf("%v", err)
		return nil, fmt.Errorf("Could not create object %v (%v) from cache", Obj.ObjectID, Obj.Name)
	}

	return Obj, nil
}

// Rename renames file in Google Drive
func (d *Client) Rename(object *APIObject, OldParent string, NewParent string, NewName string) error {
	client, err := d.getClient()
	if nil != err {
		Log.Debugf("%v", err)
		return fmt.Errorf("Could not get Google Drive client")
	}

	if _, err := client.Files.Update(object.ObjectID, &gdrive.File{Name: NewName}).RemoveParents(OldParent).AddParents(NewParent).SupportsAllDrives(true).Do(); nil != err {
		Log.Debugf("%v", err)
		return fmt.Errorf("Could not rename object %v (%v) from API", object.ObjectID, object.Name)
	}

	object.Name = NewName
	for i, p := range object.Parents {
		if p == OldParent {
			object.Parents = append(object.Parents[:i], object.Parents[i+1:]...)
			break
		}
	}
	object.Parents = append(object.Parents, NewParent)

	if err := d.cache.UpdateObject(object); nil != err {
		Log.Debugf("%v", err)
		return fmt.Errorf("Could not rename object %v (%v) from cache", object.ObjectID, object.Name)
	}

	return nil
}

// mapFileToObject maps a Google Drive file to APIObject
func (d *Client) mapFileToObject(file *gdrive.File) (*APIObject, error) {
	Log.Tracef("Converting Google Drive file: %v", file)

	var err error
	targetFile := file
	if file.MimeType == shortcutMimeType && file.ShortcutDetails != nil {
		targetFile, err = d.GetFileById(file.ShortcutDetails.TargetId)
		if err != nil {
			return nil, err
		}
	}

	lastModified, err := time.Parse(time.RFC3339, targetFile.ModifiedTime)
	if nil != err {
		Log.Debugf("%v", err)
		Log.Warningf("Could not parse last modified date for object %v (%v)", file.Id, file.Name)
		lastModified = time.Now()
	}

	var downloadURL string
	if "" != targetFile.HeadRevisionId {
		downloadURL = fmt.Sprintf("https://www.googleapis.com/drive/v3/files/%v/revisions/%v?alt=media", targetFile.Id, targetFile.HeadRevisionId)
	} else {
		downloadURL = fmt.Sprintf("https://www.googleapis.com/drive/v3/files/%v?alt=media", targetFile.Id)
	}

	return &APIObject{
		ObjectID:     file.Id,
		Name:         file.Name,
		IsDir:        targetFile.MimeType == folderMimeType,
		LastModified: lastModified,
		Size:         uint64(targetFile.Size),
		DownloadURL:  downloadURL,
		Parents:      file.Parents,
		CanTrash:     file.Capabilities.CanTrash,
		MD5Checksum:  targetFile.Md5Checksum,
		RevisionID:   targetFile.HeadRevisionId,
	}, err
}
