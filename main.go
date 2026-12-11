package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path"
	"sort"
	"strings"
)

// intentosArranque es el limite de veces que se intenta arrancar el
// contenedor cuando Docker contesta que el puerto del host esta ocupado.
const intentosArranque = 5

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "uso: mh deploy [--port <puerto>] <repo>")
		os.Exit(1)
	}

	comando := os.Args[1]

	switch comando {
	case "deploy":
		if err := ejecutarDeploy(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, "error:", err)
			os.Exit(1)
		}

	default:
		fmt.Fprintf(os.Stderr, "error: comando desconocido %q\n", comando)
		os.Exit(1)
	}
}

func ejecutarDeploy(args []string) error {
	repo, puertoFlag, err := parsearDeploy(args)
	if err != nil {
		return err
	}

	ruta, err := os.MkdirTemp("", "mh-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(ruta)

	cmd := exec.Command("git", "clone", "--depth", "1", repo, ruta)
	cmd.Stdout = os.Stderr
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("no se pudo clonar %s: %w", repo, err)
	}

	cmd = exec.Command("git", "rev-parse", "HEAD")
	cmd.Dir = ruta
	salida, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("no se pudo leer el SHA: %w", err)
	}
	sha := strings.TrimSpace(string(salida))

	imagen := nombreImagen(repo, sha)

	// La salida de docker build va a stderr para que stdout solo lleve el
	// resultado parseable del deploy.
	cmdDocker := exec.Command("docker", "build", "-t", imagen, ruta)
	cmdDocker.Stdout = os.Stderr
	cmdDocker.Stderr = os.Stderr
	if err := cmdDocker.Run(); err != nil {
		return fmt.Errorf("no se pudo construir la imagen %s: %w", imagen, err)
	}

	// MH-12: el puerto de dentro del contenedor sale del EXPOSE de la imagen,
	// salvo que --port lo diga explicitamente.
	expuestos, err := leerPuertosExpuestos(imagen)
	if err != nil {
		return err
	}
	puertoContenedor, err := decidirPuertoContenedor(expuestos, puertoFlag)
	if err != nil {
		return err
	}

	// MH-13: se arranca en un puerto libre del host y solo en loopback.
	id, puertoHost, err := arrancarConReintentos(
		intentosArranque,
		puertoLibre,
		func(puertoHost int) (string, error) {
			return dockerRun(imagen, puertoHost, puertoContenedor)
		},
	)
	if err != nil {
		return err
	}

	// Salida pensada para que MH-15 la parsee: una clave=valor por linea.
	fmt.Printf("image=%s\n", imagen)
	fmt.Printf("container_id=%s\n", id)
	fmt.Printf("host_port=%d\n", puertoHost)
	fmt.Printf("container_port=%d\n", puertoContenedor.numero)
	fmt.Printf("address=127.0.0.1:%d\n", puertoHost)

	return nil
}

// parsearDeploy lee los argumentos de `mh deploy`. El paquete flag deja de
// parsear en el primer posicional, asi que alternamos entre parsear banderas y
// consumir un posicional; de ese modo funcionan los dos ordenes:
// `mh deploy --port 8080 repo` y `mh deploy repo --port 8080`.
func parsearDeploy(args []string) (repo string, puerto int, err error) {
	fs := flag.NewFlagSet("deploy", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	puertoFlag := fs.Int("port", 0, "puerto que escucha la app dentro del contenedor")

	var posicionales []string
	resto := args
	for len(resto) > 0 {
		if err := fs.Parse(resto); err != nil {
			return "", 0, fmt.Errorf("argumentos invalidos: %w", err)
		}
		resto = fs.Args()
		if len(resto) == 0 {
			break
		}
		posicionales = append(posicionales, resto[0])
		resto = resto[1:]
	}

	switch len(posicionales) {
	case 0:
		return "", 0, errors.New("falta el repo: uso `mh deploy [--port <puerto>] <repo>`")
	case 1:
	default:
		return "", 0, fmt.Errorf("se esperaba un solo repo, llegaron %d: %s",
			len(posicionales), strings.Join(posicionales, " "))
	}

	if *puertoFlag != 0 && !puertoValido(*puertoFlag) {
		return "", 0, fmt.Errorf("--port %d esta fuera de rango (1-65535)", *puertoFlag)
	}

	return posicionales[0], *puertoFlag, nil
}

func puertoValido(p int) bool {
	return p >= 1 && p <= 65535
}

func nombreImagen(repo, sha string) string {
	nombre := path.Base(repo)
	nombre = strings.TrimSuffix(nombre, ".git")
	nombre = strings.ToLower(nombre)
	return fmt.Sprintf("mh/%s:%s", nombre, sha)
}

// puertoExpuesto es un puerto declarado en el EXPOSE de la imagen.
type puertoExpuesto struct {
	numero    int
	protocolo string
}

func (p puertoExpuesto) String() string {
	return fmt.Sprintf("%d/%s", p.numero, p.protocolo)
}

func leerPuertosExpuestos(imagen string) ([]puertoExpuesto, error) {
	cmd := exec.Command("docker", "image", "inspect",
		"--format", "{{json .Config.ExposedPorts}}", imagen)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	salida, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("no se pudo inspeccionar la imagen %s: %w: %s",
			imagen, err, strings.TrimSpace(stderr.String()))
	}
	return parsearPuertosExpuestos(string(salida))
}

// parsearPuertosExpuestos lee la salida de
// `docker image inspect --format '{{json .Config.ExposedPorts}}'`, que es
// `null` cuando la imagen no declara nada y `{"8080/tcp":{}}` cuando si.
// Los devuelve ordenados por numero para que la salida sea determinista.
func parsearPuertosExpuestos(salida string) ([]puertoExpuesto, error) {
	texto := strings.TrimSpace(salida)
	if texto == "" || texto == "null" || texto == "{}" {
		return nil, nil
	}

	var crudo map[string]json.RawMessage
	if err := json.Unmarshal([]byte(texto), &crudo); err != nil {
		return nil, fmt.Errorf("no se pudo leer ExposedPorts %q: %w", texto, err)
	}

	puertos := make([]puertoExpuesto, 0, len(crudo))
	for clave := range crudo {
		p, err := parsearClavePuerto(clave)
		if err != nil {
			return nil, err
		}
		puertos = append(puertos, p)
	}

	sort.Slice(puertos, func(i, j int) bool {
		if puertos[i].numero != puertos[j].numero {
			return puertos[i].numero < puertos[j].numero
		}
		return puertos[i].protocolo < puertos[j].protocolo
	})

	return puertos, nil
}

// parsearClavePuerto lee una clave de ExposedPorts: "8080/tcp", o "8080" a
// secas, que Docker entiende como tcp.
func parsearClavePuerto(clave string) (puertoExpuesto, error) {
	numeroTexto, protocolo := clave, "tcp"
	if i := strings.LastIndex(clave, "/"); i >= 0 {
		numeroTexto, protocolo = clave[:i], strings.ToLower(clave[i+1:])
	}

	numero := 0
	if numeroTexto == "" {
		return puertoExpuesto{}, fmt.Errorf("puerto expuesto invalido %q", clave)
	}
	for _, c := range numeroTexto {
		if c < '0' || c > '9' {
			return puertoExpuesto{}, fmt.Errorf("puerto expuesto invalido %q", clave)
		}
		numero = numero*10 + int(c-'0')
		if numero > 65535 {
			return puertoExpuesto{}, fmt.Errorf("puerto expuesto invalido %q", clave)
		}
	}
	if !puertoValido(numero) || protocolo == "" {
		return puertoExpuesto{}, fmt.Errorf("puerto expuesto invalido %q", clave)
	}

	return puertoExpuesto{numero: numero, protocolo: protocolo}, nil
}

// decidirPuertoContenedor elige el puerto de dentro del contenedor (MH-12).
// --port explicito siempre gana; si no, vale el EXPOSE cuando declara
// exactamente uno; con ninguno o con varios se falla pidiendo --port en vez
// de adivinar.
func decidirPuertoContenedor(expuestos []puertoExpuesto, puertoFlag int) (puertoExpuesto, error) {
	if puertoFlag != 0 {
		if !puertoValido(puertoFlag) {
			return puertoExpuesto{}, fmt.Errorf("--port %d esta fuera de rango (1-65535)", puertoFlag)
		}
		return puertoExpuesto{numero: puertoFlag, protocolo: "tcp"}, nil
	}

	switch len(expuestos) {
	case 1:
		return expuestos[0], nil
	case 0:
		return puertoExpuesto{}, errors.New(
			"la imagen no declara ningun EXPOSE: pasa --port <puerto> con el puerto que escucha la app")
	default:
		nombres := make([]string, 0, len(expuestos))
		for _, p := range expuestos {
			nombres = append(nombres, p.String())
		}
		return puertoExpuesto{}, fmt.Errorf(
			"la imagen declara varios EXPOSE (%s): pasa --port <puerto> para elegir uno",
			strings.Join(nombres, ", "))
	}
}

// puertoLibre pide un puerto al sistema en loopback y lo suelta antes de
// devolverlo. Hay una ventana entre el cierre y el `docker run`, por eso
// arrancarConReintentos vuelve a intentarlo si el puerto se ocupa.
func puertoLibre() (int, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, fmt.Errorf("no se pudo pedir un puerto libre: %w", err)
	}
	defer l.Close()

	dir, ok := l.Addr().(*net.TCPAddr)
	if !ok {
		return 0, fmt.Errorf("direccion inesperada al pedir un puerto libre: %v", l.Addr())
	}
	return dir.Port, nil
}

// arrancarConReintentos pide un puerto libre y arranca el contenedor, y si
// Docker contesta que el puerto ya esta ocupado lo vuelve a intentar con otro,
// hasta `intentos` veces.
func arrancarConReintentos(
	intentos int,
	pedirPuerto func() (int, error),
	correr func(puertoHost int) (string, error),
) (id string, puertoHost int, err error) {
	if intentos < 1 {
		intentos = 1
	}

	var ultimo error
	for i := 0; i < intentos; i++ {
		puerto, err := pedirPuerto()
		if err != nil {
			return "", 0, err
		}

		id, err := correr(puerto)
		if err == nil {
			return id, puerto, nil
		}
		if !esPuertoOcupado(err) {
			return "", 0, err
		}
		ultimo = err
	}

	return "", 0, fmt.Errorf("no se pudo arrancar el contenedor en %d intentos, "+
		"el puerto del host se ocupo cada vez: %w", intentos, ultimo)
}

// esPuertoOcupado reconoce el error de Docker cuando el puerto del host ya
// esta cogido; cualquier otro fallo no se reintenta.
func esPuertoOcupado(err error) bool {
	if err == nil {
		return false
	}
	texto := strings.ToLower(err.Error())
	marcas := []string{
		"port is already allocated",
		"address already in use",
		"only one usage of each socket address",
		"bind for 127.0.0.1",
		"ports are not available",
	}
	for _, m := range marcas {
		if strings.Contains(texto, m) {
			return true
		}
	}
	return false
}

// dockerRun arranca el contenedor en segundo plano publicando el puerto solo
// en loopback: nunca 0.0.0.0 ni todas las interfaces, al exterior se sale por
// Caddy (MH-14/MH-15). No espera a que el proceso de dentro escuche: eso es
// MH-17.
func dockerRun(imagen string, puertoHost int, puertoContenedor puertoExpuesto) (string, error) {
	publicacion := fmt.Sprintf("127.0.0.1:%d:%d/%s",
		puertoHost, puertoContenedor.numero, puertoContenedor.protocolo)

	cmd := exec.Command("docker", "run", "-d", "-p", publicacion, imagen)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("docker run -p %s fallo: %w: %s",
			publicacion, err, strings.TrimSpace(stderr.String()))
	}

	id := strings.TrimSpace(stdout.String())
	if id == "" {
		return "", fmt.Errorf("docker run -p %s no devolvio el id del contenedor", publicacion)
	}
	return id, nil
}
