package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path"
	"sort"
	"strings"
)

// intentosArranque es el limite de veces que se intenta arrancar el
// contenedor cuando Docker contesta que el puerto del host esta ocupado.
const intentosArranque = 5

const usoDeploy = "uso: mh deploy [--port <puerto>] <repo>"

func main() {
	os.Exit(ejecutar(os.Args[1:], os.Stdout, os.Stderr))
}

// ejecutar reparte el comando y devuelve el codigo de salida, en vez de llamar
// a os.Exit, para que los codigos se puedan probar.
func ejecutar(args []string, stdout, stderr io.Writer) int {
	if len(args) < 1 {
		fmt.Fprintln(stderr, usoDeploy)
		return 1
	}

	switch comando := args[0]; comando {
	case "deploy":
		if err := ejecutarDeploy(args[1:]); err != nil {
			// --help y -h no son un error: se pidio el uso, se imprime y se
			// sale con 0.
			if errors.Is(err, flag.ErrHelp) {
				fmt.Fprintln(stdout, usoDeploy)
				return 0
			}
			fmt.Fprintln(stderr, "error:", err)
			return 1
		}
		return 0

	default:
		fmt.Fprintf(stderr, "error: comando desconocido %q\n", comando)
		return 1
	}
}

func ejecutarDeploy(args []string) error {
	opciones, err := parsearDeploy(args)
	if err != nil {
		return err
	}
	repo := opciones.repo

	ruta, err := os.MkdirTemp("", "mh-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(ruta)

	cmd := exec.Command("git", argumentosClone(repo, ruta)...)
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
	puertoContenedor, err := decidirPuertoContenedor(expuestos, opciones.puerto, opciones.puertoDado)
	if err != nil {
		return err
	}

	// MH-13: se arranca en un puerto libre del host y solo en loopback. El
	// sondeo va por el mismo protocolo que se publica: un numero libre en TCP
	// puede estar cogido en UDP, son espacios independientes.
	id, puertoHost, err := arrancarConReintentos(
		intentosArranque,
		func() (int, error) { return puertoLibre(puertoContenedor.protocolo) },
		func(puertoHost int) (string, error) {
			return dockerCrearYArrancar(imagen, puertoHost, puertoContenedor)
		},
	)
	if err != nil {
		return err
	}

	for _, linea := range lineasSalida(imagen, id, puertoHost, puertoContenedor) {
		fmt.Println(linea)
	}
	return nil
}

// argumentosClone arma el `git clone`. El `--` es obligatorio: sin el, un repo
// que empiece por `-` lo lee git como una opcion en vez de como repositorio, y
// asi se puede colar p.ej. --upload-pack.
func argumentosClone(repo, ruta string) []string {
	return []string{"clone", "--depth", "1", "--", repo, ruta}
}

// lineasSalida es lo que va a stdout, una clave=valor por linea, para que
// MH-15 lo parsee sin esfuerzo. protocol va explicito porque con udp soportado
// container_port por si solo no distingue 53/tcp de 53/udp.
func lineasSalida(imagen, id string, puertoHost int, puertoContenedor puertoExpuesto) []string {
	return []string{
		fmt.Sprintf("image=%s", imagen),
		fmt.Sprintf("container_id=%s", id),
		fmt.Sprintf("host_port=%d", puertoHost),
		fmt.Sprintf("container_port=%d", puertoContenedor.numero),
		fmt.Sprintf("protocol=%s", puertoContenedor.protocolo),
		fmt.Sprintf("address=127.0.0.1:%d", puertoHost),
	}
}

// opcionesDeploy son los argumentos ya parseados de `mh deploy`.
type opcionesDeploy struct {
	repo string
	// puerto es el valor de --port, y puertoDado dice si la bandera venia.
	// Hacen falta los dos para distinguir `--port 0`, que es invalido, de no
	// pasar la bandera, que deja decidir al EXPOSE de la imagen.
	puerto     int
	puertoDado bool
}

// parsearDeploy lee los argumentos de `mh deploy`. El paquete flag deja de
// parsear en el primer posicional, asi que alternamos entre parsear banderas y
// consumir un posicional; de ese modo funcionan los dos ordenes:
// `mh deploy --port 8080 repo` y `mh deploy repo --port 8080`.
func parsearDeploy(args []string) (opcionesDeploy, error) {
	fs := flag.NewFlagSet("deploy", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	puertoFlag := fs.Int("port", 0, "puerto que escucha la app dentro del contenedor")

	var posicionales []string
	resto := args
	for len(resto) > 0 {
		if err := fs.Parse(resto); err != nil {
			// --help y -h no son argumentos invalidos: suben tal cual para
			// que ejecutar imprima el uso y salga con 0.
			if errors.Is(err, flag.ErrHelp) {
				return opcionesDeploy{}, err
			}
			return opcionesDeploy{}, fmt.Errorf("argumentos invalidos: %w", err)
		}
		resto = fs.Args()
		if len(resto) == 0 {
			break
		}
		posicionales = append(posicionales, resto[0])
		resto = resto[1:]
	}

	// fs.Visit solo recorre las banderas que se pasaron de verdad, asi que es
	// lo que separa `--port 0` de la ausencia de --port.
	puertoDado := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "port" {
			puertoDado = true
		}
	})

	switch len(posicionales) {
	case 0:
		return opcionesDeploy{}, fmt.Errorf("falta el repo: %s", usoDeploy)
	case 1:
	default:
		return opcionesDeploy{}, fmt.Errorf("se esperaba un solo repo, llegaron %d: %s",
			len(posicionales), strings.Join(posicionales, " "))
	}

	// Un repo que empieza por `-` no se acepta: aunque el clone lleva `--`, una
	// cadena asi casi siempre es un argumento mal montado, y vale mas decirlo
	// que intentar clonar algo que git va a rechazar igual.
	repo := posicionales[0]
	if strings.HasPrefix(repo, "-") {
		return opcionesDeploy{}, fmt.Errorf(
			"el repo %q empieza por '-': git lo leeria como una opcion, no como un repositorio", repo)
	}

	// Un --port invalido se rechaza aqui, antes de clonar y construir, para no
	// gastar un build entero en un deploy que ya no puede salir bien.
	if puertoDado && !puertoValido(*puertoFlag) {
		return opcionesDeploy{}, fmt.Errorf("--port %d esta fuera de rango (1-65535)", *puertoFlag)
	}

	return opcionesDeploy{repo: repo, puerto: *puertoFlag, puertoDado: puertoDado}, nil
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
func decidirPuertoContenedor(expuestos []puertoExpuesto, puertoFlag int, puertoDado bool) (puertoExpuesto, error) {
	if puertoDado {
		if !puertoValido(puertoFlag) {
			return puertoExpuesto{}, fmt.Errorf("--port %d esta fuera de rango (1-65535)", puertoFlag)
		}
		return protocoloDelPuertoDado(expuestos, puertoFlag)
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

// protocoloDelPuertoDado respeta el protocolo que la imagen declara para el
// puerto que pide --port: si la imagen expone 53/udp, `--port 53` tiene que
// publicar udp y no tcp. Si ninguna declaracion casa, se usa tcp, que es lo
// que asume Docker; y si el mismo numero esta declarado en varios protocolos
// se falla, porque elegir uno seria adivinar.
func protocoloDelPuertoDado(expuestos []puertoExpuesto, puerto int) (puertoExpuesto, error) {
	var casan []puertoExpuesto
	for _, p := range expuestos {
		if p.numero == puerto {
			casan = append(casan, p)
		}
	}

	switch len(casan) {
	case 1:
		return casan[0], nil
	case 0:
		return puertoExpuesto{numero: puerto, protocolo: "tcp"}, nil
	default:
		nombres := make([]string, 0, len(casan))
		for _, p := range casan {
			nombres = append(nombres, p.String())
		}
		return puertoExpuesto{}, fmt.Errorf(
			"la imagen declara el puerto %d en varios protocolos (%s): "+
				"no se puede elegir uno sin adivinar",
			puerto, strings.Join(nombres, ", "))
	}
}

// puertoLibreDe pide al sistema un puerto libre en loopback para el protocolo
// que se va a publicar y lo suelta antes de devolverlo. Devuelve la direccion
// entera, no solo el numero, para que se pueda comprobar que de verdad es
// loopback. Hay una ventana entre el cierre y el arranque del contenedor, por
// eso arrancarConReintentos vuelve a intentarlo si el puerto se ocupa.
//
// El protocolo importa: tcp y udp son espacios de puertos independientes, asi
// que sondear en tcp no dice nada de si el numero esta libre en udp.
func puertoLibreDe(protocolo string) (netip.AddrPort, error) {
	switch protocolo {
	case "tcp":
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			return netip.AddrPort{}, fmt.Errorf("no se pudo pedir un puerto tcp libre: %w", err)
		}
		defer l.Close()
		return direccionDe(l.Addr())

	case "udp":
		c, err := net.ListenPacket("udp", "127.0.0.1:0")
		if err != nil {
			return netip.AddrPort{}, fmt.Errorf("no se pudo pedir un puerto udp libre: %w", err)
		}
		defer c.Close()
		return direccionDe(c.LocalAddr())

	default:
		return netip.AddrPort{}, fmt.Errorf(
			"protocolo %q desconocido al pedir un puerto libre", protocolo)
	}
}

// puertoLibre es puertoLibreDe cuando solo hace falta el numero.
func puertoLibre(protocolo string) (int, error) {
	dir, err := puertoLibreDe(protocolo)
	if err != nil {
		return 0, err
	}
	return int(dir.Port()), nil
}

func direccionDe(addr net.Addr) (netip.AddrPort, error) {
	switch a := addr.(type) {
	case *net.TCPAddr:
		return a.AddrPort(), nil
	case *net.UDPAddr:
		return a.AddrPort(), nil
	default:
		return netip.AddrPort{}, fmt.Errorf("direccion inesperada al pedir un puerto libre: %v", addr)
	}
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

	// No se afirma que el puerto estuviera ocupado: "ports are not available"
	// entra en el reintento sin probar por si solo que lo estuviera.
	return "", 0, fmt.Errorf("no se pudo publicar el puerto del host en %d intentos; "+
		"el ultimo error fue: %w", intentos, ultimo)
}

// marcasPuertoOcupado son los textos con los que Docker dice que no pudo coger
// el puerto del host. "ports are not available" es el mensaje generico de
// publicacion de Windows y tambien sale cuando el puerto esta prohibido por
// permisos, asi que solo cuenta si no viene con una marca de permisos.
var marcasPuertoOcupado = []string{
	"port is already allocated",
	"address already in use",
	"only one usage of each socket address",
	"ports are not available",
}

// marcasSinPermiso son fallos de permisos al publicar: el puerto no esta
// ocupado, reintentar con otro no arregla nada y hace falta que lo mire una
// persona, asi que el error sale tal cual en vez de dar cinco vueltas.
var marcasSinPermiso = []string{
	"forbidden by its access permissions",
	"permission denied",
	"access is denied",
	"operation not permitted",
}

// errorNoReintentable envuelve un fallo que no se debe reintentar aunque su
// texto parezca de puerto ocupado. Se usa cuando no se pudo borrar el
// contenedor del intento fallido: reintentar ahi dejaria un contenedor muerto
// detras en cada vuelta.
type errorNoReintentable struct{ err error }

func (e errorNoReintentable) Error() string { return e.err.Error() }

func (e errorNoReintentable) Unwrap() error { return e.err }

// esPuertoOcupado reconoce el error de Docker cuando el puerto del host ya
// esta cogido; cualquier otro fallo, los de permisos incluidos, no se
// reintenta.
func esPuertoOcupado(err error) bool {
	if err == nil {
		return false
	}

	var noReintentable errorNoReintentable
	if errors.As(err, &noReintentable) {
		return false
	}

	texto := strings.ToLower(err.Error())

	for _, m := range marcasSinPermiso {
		if strings.Contains(texto, m) {
			return false
		}
	}
	for _, m := range marcasPuertoOcupado {
		if strings.Contains(texto, m) {
			return true
		}
	}
	return false
}

// especificacionPublicacion arma el argumento de -p: el puerto se publica solo
// en loopback, nunca en 0.0.0.0 ni en todas las interfaces, porque al exterior
// se sale por Caddy (MH-14/MH-15).
func especificacionPublicacion(puertoHost int, puertoContenedor puertoExpuesto) string {
	return fmt.Sprintf("127.0.0.1:%d:%d/%s",
		puertoHost, puertoContenedor.numero, puertoContenedor.protocolo)
}

// idCorto acorta un id de contenedor para los mensajes, como hace Docker.
func idCorto(id string) string {
	if len(id) > 12 {
		return id[:12]
	}
	return id
}

// dockerCrearYArrancar deja el contenedor corriendo en segundo plano. Va en dos
// pasos, create y start, en vez de un `docker run -d`: el choque de puertos
// salta al arrancar, y `docker run -d` no imprime el id cuando el arranque
// falla, asi que sin el id no se podria borrar el contenedor que queda creado y
// muerto. No espera a que el proceso de dentro escuche: eso es MH-17.
func dockerCrearYArrancar(imagen string, puertoHost int, puertoContenedor puertoExpuesto) (string, error) {
	publicacion := especificacionPublicacion(puertoHost, puertoContenedor)

	id, err := dockerSalida("create", "-p", publicacion, imagen)
	if err != nil {
		return "", fmt.Errorf("docker create -p %s fallo: %w", publicacion, err)
	}
	if id == "" {
		return "", fmt.Errorf("docker create -p %s no devolvio el id del contenedor", publicacion)
	}

	if _, err := dockerSalida("start", id); err != nil {
		// El contenedor existe aunque no haya arrancado: si no se borra, cada
		// reintento deja uno muerto por ahi.
		if errBorrado := dockerBorrar(id); errBorrado != nil {
			// Sin limpieza no se reintenta: cada vuelta mas dejaria otro
			// contenedor creado y sin borrar.
			return "", errorNoReintentable{fmt.Errorf(
				"docker start %s fallo: %w (y no se pudo borrar el contenedor, no se reintenta: %v)",
				idCorto(id), err, errBorrado)}
		}
		return "", fmt.Errorf("docker start con -p %s fallo: %w", publicacion, err)
	}

	return id, nil
}

// dockerSalida corre docker y devuelve su stdout. El stderr va dentro del error
// para que esPuertoOcupado pueda leer el motivo. Es una variable de paquete
// para poder probar sin Docker la secuencia de dockerCrearYArrancar.
var dockerSalida = func(args ...string) (string, error) {
	cmd := exec.Command("docker", args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		texto := strings.TrimSpace(stderr.String())
		if texto == "" {
			return "", err
		}
		return "", fmt.Errorf("%w: %s", err, texto)
	}
	return strings.TrimSpace(stdout.String()), nil
}

func dockerBorrar(id string) error {
	_, err := dockerSalida("rm", "-f", id)
	return err
}
