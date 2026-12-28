package config

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io/ioutil"
	"os"
	"strings"

	. "github.com/claudetech/loggo/default"
)

// Config describes the basic configuration architecture
type Config struct {
	ClientID           string
	ClientSecret       string
	ServiceAccountFile string // Path to service account JSON (bypasses OAuth)
}

// Read reads the configuration based on a filesystem path
func Read(configPath string) (*Config, error) {
	configFile, err := ioutil.ReadFile(configPath)
	if nil != err {
		return nil, fmt.Errorf("Could not read config file in %v", configPath)
	}

	var config Config
	json.Unmarshal(configFile, &config)
	return &config, nil
}

// Create creates the configuration by requesting from stdin
func Create(configPath string) (*Config, error) {
	var config Config
	reader := bufio.NewReader(os.Stdin)

	fmt.Println("")
	fmt.Println("=================================================================")
	fmt.Println("  PLEXDRIVE - CONFIGURACION")
	fmt.Println("=================================================================")
	fmt.Println("")
	fmt.Println("  Metodo de autenticacion con Google Drive:")
	fmt.Println("")
	fmt.Println("  1. OAuth (ClientID + ClientSecret)")
	fmt.Println("     Requiere autorizar desde el navegador la primera vez.")
	fmt.Println("     El token se renueva automaticamente despues.")
	fmt.Println("")
	fmt.Println("  2. Service Account (JSON key file)")
	fmt.Println("     Instalacion desatendida. No requiere interaccion humana.")
	fmt.Println("     La cuenta de servicio debe tener acceso al Shared Drive.")
	fmt.Println("")
	fmt.Print("  Elige metodo (1/2): ")

	answer, _ := reader.ReadString('\n')
	answer = strings.TrimSpace(answer)

	if answer == "2" {
		fmt.Println("")
		fmt.Println("  Ruta al archivo JSON de la cuenta de servicio.")
		fmt.Println("  Ejemplo: /home/usuario/.plexdrive/service-account.json")
		fmt.Println("")
		fmt.Print("  Ruta: ")
		saPath, _ := reader.ReadString('\n')
		saPath = strings.TrimSpace(saPath)
		if saPath == "" {
			return nil, fmt.Errorf("Debes indicar la ruta al archivo JSON de la cuenta de servicio")
		}
		if _, err := os.Stat(saPath); os.IsNotExist(err) {
			return nil, fmt.Errorf("No se encontro el archivo: %v", saPath)
		}
		config.ServiceAccountFile = saPath
		fmt.Println("")
		fmt.Println("  Cuenta de servicio configurada.")
	} else {
		fmt.Println("")
		fmt.Println("  Pasos para obtener ClientID y ClientSecret:")
		fmt.Println("  1. Ve a https://console.developers.google.com/")
		fmt.Println("  2. Crea un proyecto nuevo")
		fmt.Println("  3. Activa la Google Drive API en la biblioteca")
		fmt.Println("  4. Ve a Credenciales → Crear credenciales → OAuth client ID")
		fmt.Println("  5. Tipo de aplicacion: Desktop app")
		fmt.Println("")
		fmt.Print("  Client ID: ")
		if _, err := fmt.Scan(&config.ClientID); err != nil {
			Log.Debugf("%v", err)
			return nil, fmt.Errorf("Unable to read client id")
		}
		fmt.Print("  Client Secret: ")
		if _, err := fmt.Scan(&config.ClientSecret); err != nil {
			Log.Debugf("%v", err)
			return nil, fmt.Errorf("Unable to read client secret")
		}
	}

	configJSON, err := json.MarshalIndent(&config, "", "  ")
	if nil != err {
		Log.Debugf("%v", err)
		return nil, fmt.Errorf("Could not generate config.json content")
	}

	if err := ioutil.WriteFile(configPath, configJSON, 0600); nil != err {
		Log.Debugf("%v", err)
		return nil, fmt.Errorf("Could not generate config.json file")
	}

	fmt.Println("")
	fmt.Printf("  Configuracion guardada en: %v\n", configPath)
	fmt.Println("")

	return &config, nil
}
