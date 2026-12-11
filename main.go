package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"path"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

// intentosArranque es el limite de veces que se intenta arrancar el
// contenedor cuando Docker contesta que el puerto del host esta ocupado.
const intentosArranque = 5

const usoDeploy = "uso: mh deploy [--port <puerto>] [--caddy-admin <host:puerto>] " +
	"[--caddy-server <nombre>] [--base-domain <dominio>] [--reserved-hosts <host,host>] <repo>"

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

	// MH-15: el nombre de la app, su host y la colision con un nombre ya
	// tomado se resuelven ANTES de clonar y construir, igual que un --port
	// invalido. Fallar al final gastaria un clone y un build enteros en un
	// deploy que ya no podia salir bien; eso fue un hallazgo de la revision
	// anterior.
	app := nombreApp(repo)
	if err := comprobarNombreApp(app); err != nil {
		return err
	}
	host := hostDeApp(app, opciones.dominioBase)
	if err := comprobarHostReservado(host, opciones.hostsReservados); err != nil {
		return err
	}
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

	caddy := nuevoClienteCaddy(opciones.adminCaddy, opciones.servidorCaddy)
	lineas, err := desplegarImagen(imagen, app, host, opciones, caddy.publicarRutaAntesDelRespaldo)
	if err != nil {
		// Si el contenedor quedo arriba, desplegarImagen devuelve sus lineas
		// aunque haya error: van a stderr, porque stdout es solo para un
		// deploy que salio bien.
		for _, linea := range lineas {
			fmt.Fprintln(os.Stderr, linea)
		}
		return err
	}
	for _, linea := range lineas {
		fmt.Println(linea)
	}
	return nil
}

// desplegarImagen es todo lo que viene despues de construir la imagen: leer el
// EXPOSE, decidir el puerto, rechazar lo que no se puede rutear, arrancar el
// contenedor y publicar la ruta en Caddy. Va aparte de ejecutarDeploy para
// poder probar la secuencia entera sustituyendo dockerSalida y publicar, sin
// git, sin Docker y sin Caddy.
func desplegarImagen(
	imagen, app, host string,
	opciones opcionesDeploy,
	publicar func(rutaCaddy) error,
) ([]string, error) {
	// MH-12: el puerto de dentro del contenedor sale del EXPOSE de la imagen,
	// salvo que --port lo diga explicitamente.
	expuestos, err := leerPuertosExpuestos(imagen)
	if err != nil {
		return nil, err
	}
	puertoContenedor, err := decidirPuertoContenedor(expuestos, opciones.puerto, opciones.puertoDado)
	if err != nil {
		return nil, err
	}

	// MH-15: el protocolo solo se sabe al inspeccionar la imagen, asi que el
	// rechazo cae aqui, justo despues de la inspeccion y ANTES de docker
	// create y start: si cayera al publicar la ruta ya habria un contenedor
	// arriba que nadie va a rutear.
	if err := comprobarProtocoloRuteable(puertoContenedor); err != nil {
		return nil, err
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
		return nil, err
	}

	// MH-15: el upstream sale de direccionLoopback(puertoHost), el mismo valor
	// que imprime la linea address= de MH-13. No se recalcula el puerto por
	// otro camino ni se vuelve a sondear: el contenedor ya esta publicado ahi.
	destino := direccionLoopback(puertoHost)
	lineas := lineasSalida(imagen, id, puertoHost, puertoContenedor, host)
	if err := publicar(rutaDeApp(app, host, destino)); err != nil {
		// El contenedor ya esta arriba. No se borra solo (deshacer el arranque
		// es una decision que no toca a este PR), asi que se devuelven las
		// lineas igualmente: ejecutarDeploy las saca por stderr y el id
		// completo va en el error, para que quien limpie no tenga que ponerse
		// a adivinar con docker ps.
		return lineas, fmt.Errorf("el contenedor %s quedo arriba en %s pero la ruta de %s no se publico "+
			"(borralo con: docker rm -f %s): %w", id, destino, host, id, err)
	}
	return lineas, nil
}

// argumentosClone arma el `git clone`. El `--` es obligatorio: sin el, un repo
// que empiece por `-` lo lee git como una opcion en vez de como repositorio, y
// asi se puede colar p.ej. --upload-pack.
func argumentosClone(repo, ruta string) []string {
	return []string{"clone", "--depth", "1", "--", repo, ruta}
}

// lineasSalida es lo que va a stdout, una clave=valor por linea, para que se
// parsee sin esfuerzo. protocol va explicito porque con udp soportado
// container_port por si solo no distingue 53/tcp de 53/udp. host y url son de
// MH-15: la ruta que se acaba de publicar.
func lineasSalida(imagen, id string, puertoHost int, puertoContenedor puertoExpuesto, host string) []string {
	return []string{
		fmt.Sprintf("image=%s", imagen),
		fmt.Sprintf("container_id=%s", id),
		fmt.Sprintf("host_port=%d", puertoHost),
		fmt.Sprintf("container_port=%d", puertoContenedor.numero),
		fmt.Sprintf("protocol=%s", puertoContenedor.protocolo),
		fmt.Sprintf("address=%s", direccionLoopback(puertoHost)),
		fmt.Sprintf("host=%s", host),
		fmt.Sprintf("url=https://%s", host),
	}
}

// direccionLoopback es la direccion del host en la que queda publicado el
// contenedor. La usan la linea address= de la salida, el -p del docker create
// y el upstream de la ruta de Caddy, para que los tres no puedan desviarse
// unos de otros.
func direccionLoopback(puertoHost int) string {
	return fmt.Sprintf("127.0.0.1:%d", puertoHost)
}

// opcionesDeploy son los argumentos ya parseados de `mh deploy`.
type opcionesDeploy struct {
	repo string
	// puerto es el valor de --port, y puertoDado dice si la bandera venia.
	// Hacen falta los dos para distinguir `--port 0`, que es invalido, de no
	// pasar la bandera, que deja decidir al EXPOSE de la imagen.
	puerto     int
	puertoDado bool
	// MH-14 y MH-15: ajustes del homelab. Los tres salen de resolverAjuste, o
	// sea bandera > variable de entorno > valor por defecto.
	adminCaddy      string
	servidorCaddy   string
	dominioBase     string
	hostsReservados []string
}

// parsearDeploy lee los argumentos de `mh deploy`. El paquete flag deja de
// parsear en el primer posicional, asi que alternamos entre parsear banderas y
// consumir un posicional; de ese modo funcionan los dos ordenes:
// `mh deploy --port 8080 repo` y `mh deploy repo --port 8080`.
func parsearDeploy(args []string) (opcionesDeploy, error) {
	fs := flag.NewFlagSet("deploy", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	puertoFlag := fs.Int("port", 0, "puerto que escucha la app dentro del contenedor")
	adminFlag := fs.String("caddy-admin", adminCaddyPorDefecto,
		"direccion de la API admin de Caddy (o "+envAdminCaddy+")")
	servidorFlag := fs.String("caddy-server", servidorCaddyPorDefecto,
		"nombre del servidor http en la config de Caddy (o "+envServidorCaddy+")")
	baseFlag := fs.String("base-domain", dominioBasePorDefecto,
		"dominio base del que cuelga <app>.<base> (o "+envDominioBase+")")
	reservadosFlag := fs.String("reserved-hosts", strings.Join(hostsReservadosPorDefecto, ","),
		"hosts ya tomados, separados por comas (o "+envHostsReservados+")")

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
	// lo que separa `--port 0` de la ausencia de --port, y tambien lo que deja
	// que una bandera gane a su variable de entorno.
	dadas := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { dadas[f.Name] = true })
	puertoDado := dadas["port"]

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

	admin := resolverAjuste(*adminFlag, dadas["caddy-admin"], envAdminCaddy, adminCaddyPorDefecto)
	if admin == "" {
		return opcionesDeploy{}, errors.New("--caddy-admin esta vacio: hace falta la direccion de la API admin de Caddy")
	}
	servidor := resolverAjuste(*servidorFlag, dadas["caddy-server"], envServidorCaddy, servidorCaddyPorDefecto)
	if err := comprobarServidorCaddy(servidor); err != nil {
		return opcionesDeploy{}, err
	}

	base := resolverAjuste(*baseFlag, dadas["base-domain"], envDominioBase, dominioBasePorDefecto)
	if base == "" {
		return opcionesDeploy{}, errors.New("--base-domain esta vacio: hace falta el dominio base")
	}
	// El dominio base se comprueba igual que el nombre de la app: si entra
	// cualquier cosa, el host sale con ella dentro y queda un matcher al que
	// no llega nadie.
	if err := comprobarDominioBase(base); err != nil {
		return opcionesDeploy{}, err
	}

	return opcionesDeploy{
		repo:          repo,
		puerto:        *puertoFlag,
		puertoDado:    puertoDado,
		adminCaddy:    admin,
		servidorCaddy: servidor,
		dominioBase:   strings.ToLower(base),
		// Una lista vacia a proposito (`--reserved-hosts ""`) es valida: dice
		// que no hay nada reservado.
		hostsReservados: parsearHostsReservados(resolverAjuste(
			*reservadosFlag, dadas["reserved-hosts"], envHostsReservados,
			strings.Join(hostsReservadosPorDefecto, ","))),
	}, nil
}

// resolverAjuste resuelve un ajuste de texto con la precedencia bandera >
// variable de entorno > valor por defecto. La bandera manda aunque la variable
// este puesta, porque es lo que se escribio en esta invocacion. Una variable
// vacia o solo con espacios cuenta como no puesta; una bandera vacia, en
// cambio, se respeta tal cual, que es lo que permite vaciar la lista de hosts
// reservados a proposito.
func resolverAjuste(valorFlag string, flagDada bool, variable, porDefecto string) string {
	if flagDada {
		return strings.TrimSpace(valorFlag)
	}
	if v, hay := os.LookupEnv(variable); hay && strings.TrimSpace(v) != "" {
		return strings.TrimSpace(v)
	}
	return porDefecto
}

func puertoValido(p int) bool {
	return p >= 1 && p <= 65535
}

// nombreApp saca el nombre de la app del repo. Es el mismo nombre que etiqueta
// la imagen y el que forma el host <app>.<base> de MH-15: uno solo, para que no
// puedan acabar llamandose distinto.
func nombreApp(repo string) string {
	nombre := path.Base(repo)
	nombre = strings.TrimSuffix(nombre, ".git")
	return strings.ToLower(nombre)
}

// motivoEtiquetaInvalida dice por que una etiqueta no vale como etiqueta DNS, o
// "" si vale. Lo comparten el nombre de la app y cada trozo del dominio base,
// que acaban pegados en el mismo host.
func motivoEtiquetaInvalida(etiqueta string) string {
	switch {
	case etiqueta == "":
		return "esta vacia"
	case len(etiqueta) > 63:
		return "pasa de 63 caracteres"
	case strings.HasPrefix(etiqueta, "-"), strings.HasSuffix(etiqueta, "-"):
		return "empieza o acaba en guion"
	}

	for _, c := range etiqueta {
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' {
			return fmt.Sprintf("el caracter %q no vale", c)
		}
	}
	return ""
}

// comprobarNombreApp exige que el nombre valga como etiqueta DNS, porque va a
// ser la primera etiqueta del host. Un nombre de repo con guion bajo o con
// mayusculas raras daria un host que no resuelve, y vale mas decirlo antes de
// clonar que publicar una ruta a la que nadie puede llegar.
func comprobarNombreApp(app string) error {
	if motivo := motivoEtiquetaInvalida(app); motivo != "" {
		return fmt.Errorf("el nombre de app %q no vale como etiqueta DNS (%s): "+
			"hace falta a-z, 0-9 y guiones, sin empezar ni acabar en guion", app, motivo)
	}
	return nil
}

// comprobarDominioBase pide lo mismo al dominio base, etiqueta a etiqueta. Sin
// esto, un --base-domain "foo bar" daria el host "app.foo bar": un matcher de
// Caddy al que no llega nadie.
func comprobarDominioBase(base string) error {
	invalido := func(motivo string) error {
		return fmt.Errorf("el dominio base %q no vale como nombre DNS (%s): "+
			"hace falta a-z, 0-9, guiones y puntos, sin empezar ni acabar en guion", base, motivo)
	}

	base = strings.ToLower(strings.TrimSuffix(base, "."))
	if base == "" {
		return invalido("esta vacio")
	}
	if len(base) > 253 {
		return invalido("pasa de 253 caracteres")
	}
	for _, etiqueta := range strings.Split(base, ".") {
		if motivo := motivoEtiquetaInvalida(etiqueta); motivo != "" {
			return invalido(fmt.Sprintf("la etiqueta %q %s", etiqueta, motivo))
		}
	}
	return nil
}

// comprobarServidorCaddy comprueba el nombre del servidor, que va metido en la
// URL de la API admin. Es lista BLANCA, no lista negra de los caracteres que se
// nos ocurran: medido, un ".." dentro del path no se rechaza, se normaliza
// (GET .../servers/../servers/srv0/routes contesta 200), asi que un
// --caddy-server ".." escribiria en .../http/routes/0, que es otro sitio. Con
// lista blanca no hace falta acertar la lista de lo que mueve una URL.
func comprobarServidorCaddy(servidor string) error {
	if servidor == "" {
		return errors.New("--caddy-server esta vacio: hace falta el nombre del servidor http de Caddy")
	}
	for _, c := range servidor {
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' && c != '_' {
			return fmt.Errorf("el servidor de Caddy %q no vale: el caracter %q no esta permitido, "+
				"solo a-z, 0-9, '-' y '_' (es un nombre que va dentro de la URL de la API admin)",
				servidor, c)
		}
	}
	return nil
}

func nombreImagen(repo, sha string) string {
	return fmt.Sprintf("mh/%s:%s", nombreApp(repo), sha)
}

// puertoExpuesto es un puerto declarado en el EXPOSE de la imagen.
type puertoExpuesto struct {
	numero    int
	protocolo string
}

func (p puertoExpuesto) String() string {
	return fmt.Sprintf("%d/%s", p.numero, p.protocolo)
}

// leerPuertosExpuestos va por dockerSalida, la misma costura que usa el
// arranque: asi el stderr de Docker entra en el error y la inspeccion se puede
// probar sin Docker.
func leerPuertosExpuestos(imagen string) ([]puertoExpuesto, error) {
	salida, err := dockerSalida("image", "inspect",
		"--format", "{{json .Config.ExposedPorts}}", imagen)
	if err != nil {
		return nil, fmt.Errorf("no se pudo inspeccionar la imagen %s: %w", imagen, err)
	}
	return parsearPuertosExpuestos(salida)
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
	return fmt.Sprintf("%s:%d/%s",
		direccionLoopback(puertoHost), puertoContenedor.numero, puertoContenedor.protocolo)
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

// --- MH-14: cliente de la API de administracion de Caddy -----------------

const (
	// adminCaddyPorDefecto es donde escucha la API admin de Caddy en el
	// homelab. Se puede cambiar con --caddy-admin o con MH_CADDY_ADMIN,
	// porque en la maquina de desarrollo no hay Caddy, igual que no hay
	// Docker.
	adminCaddyPorDefecto = "localhost:2019"

	// servidorCaddyPorDefecto es el nombre del servidor http dentro de la
	// config de Caddy. srv0 es el primero que sale cuando la config viene de
	// un Caddyfile, pero un Caddyfile con sitios en puertos distintos da
	// tambien srv1, srv2..., asi que se puede cambiar con --caddy-server o
	// con MH_CADDY_SERVER.
	servidorCaddyPorDefecto = "srv0"

	// tiempoLimiteCaddy acota la peticion: si la API admin no contesta, mejor
	// un error que un deploy colgado para siempre.
	tiempoLimiteCaddy = 10 * time.Second

	// maxCuerpoError es lo que se copia del cuerpo de una respuesta de error.
	// Un cuerpo enorme o binario dentro de un mensaje de error no ayuda a
	// nadie, asi que se acota.
	maxCuerpoError = 512

	envAdminCaddy      = "MH_CADDY_ADMIN"
	envServidorCaddy   = "MH_CADDY_SERVER"
	envDominioBase     = "MH_BASE_DOMAIN"
	envHostsReservados = "MH_RESERVED_HOSTS"
)

// clienteHTTP es el cliente con el que se habla con la API admin de Caddy. Es
// una variable de paquete, igual que dockerSalida, justo para poder
// sustituirla: asi los tests no necesitan un Caddy de verdad.
var clienteHTTP = &http.Client{Timeout: tiempoLimiteCaddy}

// clienteCaddy habla con la API de administracion de Caddy.
type clienteCaddy struct {
	// admin es la direccion de la API, p.ej. localhost:2019. Se acepta con y
	// sin esquema.
	admin string
	// servidor es el nombre del servidor http en la config de Caddy.
	servidor string
	// avisos es donde van los avisos que no paran el deploy. Nil es os.Stderr.
	avisos io.Writer
}

func nuevoClienteCaddy(admin, servidor string) clienteCaddy {
	if strings.TrimSpace(admin) == "" {
		admin = adminCaddyPorDefecto
	}
	if strings.TrimSpace(servidor) == "" {
		servidor = servidorCaddyPorDefecto
	}
	return clienteCaddy{admin: strings.TrimSpace(admin), servidor: strings.TrimSpace(servidor)}
}

// avisar saca por avisos algo que el deploy no para pero que hay que contar. Va
// a stderr, como el resto de lo que no es la salida parseable del deploy.
func (c clienteCaddy) avisar(formato string, args ...any) {
	w := c.avisos
	if w == nil {
		w = os.Stderr
	}
	fmt.Fprintf(w, "aviso: "+formato+"\n", args...)
}

// base arma el prefijo de las URL de la API. Se acepta tanto `localhost:2019`
// como `http://localhost:2019`, porque las dos formas se escriben igual de
// facil en una bandera o en una variable de entorno.
func (c clienteCaddy) base() string {
	admin := strings.TrimSuffix(c.admin, "/")
	if strings.Contains(admin, "://") {
		return admin
	}
	return "http://" + admin
}

// urlConfig es la raiz de la config. Un GET sobre /config/ siempre resuelve y
// contesta la config entera (o null si no hay ninguna cargada), asi que leer
// de ahi no depende de como informe cada version de Caddy sobre un subpath que
// no existe.
func (c clienteCaddy) urlConfig() string {
	return c.base() + "/config/"
}

// urlServidor es el servidor http dentro de la config.
func (c clienteCaddy) urlServidor() string {
	return fmt.Sprintf("%s/config/apps/http/servers/%s", c.base(), c.servidor)
}

// urlRutas es el array de rutas del servidor.
func (c clienteCaddy) urlRutas() string {
	return c.urlServidor() + "/routes"
}

// urlInsertarAlPrincipio es el indice 0 del array de rutas del servidor: la
// posicion en la que se inserta la ruta de la app.
func (c clienteCaddy) urlInsertarAlPrincipio() string {
	return c.urlRutas() + "/0"
}

// rutaCaddy es una ruta del array de rutas de un servidor http de Caddy.
type rutaCaddy struct {
	// ID es el campo `@id` de Caddy, que da a la ruta un nombre propio con el
	// que direccionarla despues sin saber su posicion en el array.
	ID     string              `json:"@id"`
	Match  []coincidenciaCaddy `json:"match"`
	Handle []manejadorCaddy    `json:"handle"`
	// Terminal corta la evaluacion en cuanto la ruta coincide, para que el
	// respaldo 404 de MH-16 no se mire ya nunca para este host.
	Terminal bool `json:"terminal,omitempty"`
}

type coincidenciaCaddy struct {
	Host []string `json:"host"`
}

type manejadorCaddy struct {
	Handler   string          `json:"handler"`
	Upstreams []upstreamCaddy `json:"upstreams,omitempty"`
}

type upstreamCaddy struct {
	Dial string `json:"dial"`
}

// publicarRutaAntesDelRespaldo mete la ruta de la app en el array de rutas del
// servidor, en la posicion 0, o sea DELANTE de la ruta de respaldo que
// devuelve 404 (MH-16, que no entra en este PR y vive al final del array).
//
// EL VERBO ES PUT, NO POST, y la diferencia no es de estilo. En la API de
// Caddy, un POST sobre un array ANADE AL FINAL, mientras que un PUT sobre un
// indice INSERTA en esa posicion. Si esta ruta se anadiera con POST quedaria
// detras del respaldo; el respaldo coincide con cualquier host, asi que se
// tragaria todo el trafico y la app contestaria 404 aunque su ruta se vea
// perfecta en la config de Caddy. Ese tropiezo ya se pago una vez en este
// proyecto. Con PUT sobre .../routes/0 la ruta de la app queda delante, que es
// la unica posicion en la que puede funcionar.
func (c clienteCaddy) publicarRutaAntesDelRespaldo(ruta rutaCaddy) error {
	// Primero la forma y luego la insercion, siempre en ese orden y siempre
	// las dos: insertar en el indice 0 solo significa lo que queremos si
	// routes ya existe y es un array.
	if err := c.asegurarFormaDeLasRutas(); err != nil {
		return err
	}
	return c.escribir(http.MethodPut, c.urlInsertarAlPrincipio(), ruta, "la ruta")
}

// asegurarFormaDeLasRutas deja .../servers/<srv>/routes existiendo y siendo un
// ARRAY antes de que nadie inserte en su indice 0.
//
// Hace falta porque sin el array el PUT sobre .../routes/0 no sale bien. Medido
// contra Caddy 2.10.0 con la config minima {"admin":{...}}: con la clave routes
// ausente (o sin el servidor) ese PUT contesta HTTP 500 con
//
//	{"error":"loading new config: loading http app module: decoding module
//	config: http: json: cannot unmarshal object into Go struct field
//	Server.servers.routes of type caddyhttp.RouteList"}
//
// y la config se queda intacta. Por dentro si llega a construir
// "routes": {"0": ...}, pero eso pasa sobre la copia en memoria y, al fallar la
// carga, Caddy restaura la anterior: no queda nada malformado escrito. El
// problema es el otro: el primer deploy contra un Caddy virgen se cae con un
// 500 criptico que no dice que falta un array, justo el dia uno del homelab.
//
// La guarda no se apoya en el comportamiento de ninguna version concreta: se
// lee la config con un GET, se decide aqui, y se crea lo que falte de forma
// explicita. El camino es el mismo aunque el PUT fuera a funcionar por si solo,
// que es el caso del array vacio (la cota es idx > len, asi que con un array de
// 0 elementos el indice 0 entra bien).
func (c clienteCaddy) asegurarFormaDeLasRutas() error {
	// Se lee, se clasifica y se arregla; y si al arreglar sale un 409 se
	// vuelve a leer en vez de dar la forma por hecha. Un 409 significa
	// exactamente que la clave si estaba, o sea que la forma no era la que
	// dijo el GET: puede ser una carrera con otro deploy, o algo que el
	// clasificador no supo ver. En los dos casos lo correcto es releer y
	// reclasificar, nunca seguir adelante como si se hubiera creado.
	for intento := 1; ; intento++ {
		config, err := c.leerConfig()
		if err != nil {
			return err
		}

		forma, valor := formaDeLasRutas(config, c.servidor)
		switch forma {
		case rutasListas:
			// routes ya es un array, vacio o no: no se toca nada.
			return nil

		case rutasRaras:
			// routes esta, pero no es un array ni un null. Aqui no se escribe
			// encima: una config con esa forma la ha puesto algo o alguien, y
			// machacarla seria peor que parar.
			return errorFormaInesperada(
				fmt.Sprintf("apps/http/servers/%s/routes", c.servidor), valor, "un array")

		case servidorRaro:
			// El servidor esta y no es un objeto. Tampoco se escribe encima, y
			// el mensaje nombra el servidor, que es donde esta el problema.
			return errorFormaInesperada(
				fmt.Sprintf("apps/http/servers/%s", c.servidor), valor, "un objeto")
		}

		if intento >= intentosForma {
			return fmt.Errorf("no se pudo dejar apps/http/servers/%s/routes como un array "+
				"en %d lecturas de la config: algo la esta cambiando a la vez", c.servidor, intentosForma)
		}

		err = c.arreglarForma(forma)
		if err == nil {
			return nil
		}
		if !errors.Is(err, errYaExiste) {
			return err
		}
		// 409: la clave estaba. Se relee y se vuelve a clasificar.
	}
}

// intentosForma es cuantas veces se lee la config antes de rendirse. Con dos
// sobra para la carrera normal; la tercera es para no dar vueltas sin fin si
// algo esta tocando la config a la vez.
const intentosForma = 3

// arreglarForma hace la escritura que le falta a cada estado. No decide nada
// mas: si sale un 409, el que llama vuelve a leer.
func (c clienteCaddy) arreglarForma(forma formaRutas) error {
	switch forma {
	case rutasNull:
		// La clave routes existe y vale null. Crearla no vale: el PUT contesta
		// 409 "key already exists" porque la clave SI esta, solo que con un
		// null dentro, y entonces no se arregla nada y la insercion se cae con
		// el 500 de RouteList. Hay que REEMPLAZAR el valor.
		//
		// El verbo es PATCH, que es el honesto: PATCH exige que la clave
		// exista, que es justo lo que acaba de decir el GET. Medido contra
		// Caddy 2.10.0 con "routes": null: PATCH .../routes con [] da 200 y
		// deja routes en []. Un POST tambien, pero POST crea o reemplaza sin
		// mirar, asi que diria menos de lo que sabemos.
		return c.escribir(http.MethodPatch, c.urlRutas(), []rutaCaddy{}, "el array de rutas vacio")

	case rutasSinClave:
		// El servidor existe y no tiene routes: se crea el array VACIO, y la
		// insercion de despues ya se hace sobre un array de verdad.
		return c.escribir(http.MethodPut, c.urlRutas(), []rutaCaddy{}, "el array de rutas vacio")

	case rutasSinServidor:
		// No hay servidor (ni, puede ser, ninguno de los mapas de encima). Se
		// crea con su array de rutas vacio. Los niveles de encima (apps, http,
		// servers) son objetos en la config de Caddy, asi que crearlos como
		// mapas es lo correcto; el unico que tiene que ser array es routes, y
		// va explicito.
		if err := c.escribir(http.MethodPut, c.urlServidor(),
			servidorHTTPCaddy{Routes: []rutaCaddy{}}, "el servidor "+c.servidor); err != nil {
			return err
		}
		// El aviso va despues de crearlo de verdad, no antes: si el PUT hubiera
		// dado 409 no lo habriamos creado nosotros y avisar seria mentir.
		//
		// Un servidor creado aqui no escucha en ningun sitio: mh no inventa
		// listen. Caddy acepta el servidor asi (la config carga con 200 sin
		// queja), pero si el Caddy del homelab llama a su servidor de otra
		// forma (un Caddyfile con sitios en puertos distintos da srv1,
		// srv2...), esto no falla diciendo que no existe, lo crea, y el deploy
		// pareceria haber ido bien con la ruta colgada de un servidor que no
		// sirve nada. Por eso se avisa y por eso el nombre es configurable.
		c.avisar("no habia servidor %q en la config de Caddy y se ha creado sin listen: "+
			"no servira nada hasta que la config de Caddy diga por donde escucha. "+
			"Si tu servidor se llama de otra forma, pasalo con --caddy-server o %s",
			c.servidor, envServidorCaddy)
		return nil

	default:
		// rutasListas, rutasRaras y servidorRaro los resuelve el que llama.
		return fmt.Errorf("no hay nada que arreglar para la forma %d", forma)
	}
}

// errorFormaInesperada es el error de una config que mh no va a tocar.
func errorFormaInesperada(donde string, valor any, seEsperaba string) error {
	return fmt.Errorf("la config de Caddy tiene %s con una forma inesperada (%s en vez de %s): "+
		"mh no va a escribir encima, revisa la config antes de desplegar",
		donde, tipoJSON(valor), seEsperaba)
}

// formaRutas es en que estado esta el array de rutas en la config que se acaba
// de leer.
type formaRutas int

const (
	rutasListas      formaRutas = iota // routes existe y es un array
	rutasSinClave                      // el servidor existe y no tiene routes
	rutasNull                          // la clave routes existe y vale null
	rutasSinServidor                   // el servidor no existe
	rutasRaras                         // routes existe y no es un array ni null
	servidorRaro                       // el servidor existe y no es un objeto
)

// formaDeLasRutas mira la config leida, sin preguntarle nada mas a Caddy.
// Devuelve tambien el valor que estorba, que es lo que se nombra en el error
// cuando la forma no es la esperada.
//
// null tiene estado propio, y no vale meterlo con "no esta": la clave existe,
// asi que crearla da 409 y hay que reemplazar su valor. Y un servidor que
// existe sin ser un objeto tampoco es "no esta": si se tratara como ausente, el
// PUT daria 409 y la insercion acabaria fallando con un "invalid traversal
// path" en vez de con el mensaje de forma inesperada.
func formaDeLasRutas(config map[string]any, servidor string) (formaRutas, any) {
	servidores, ok := mapaEn(config, "apps", "http", "servers")
	if !ok {
		return rutasSinServidor, nil
	}

	crudo, hayServidor := servidores[servidor]
	if !hayServidor || crudo == nil {
		return rutasSinServidor, nil
	}
	srv, ok := crudo.(map[string]any)
	if !ok {
		return servidorRaro, crudo
	}

	rutas, hayRutas := srv["routes"]
	switch {
	case !hayRutas:
		return rutasSinClave, nil
	case rutas == nil:
		return rutasNull, nil
	}
	if _, esArray := rutas.([]any); esArray {
		return rutasListas, rutas
	}
	return rutasRaras, rutas
}

// mapaEn baja por una cadena de claves y para en cuanto una no esta o no es un
// objeto.
func mapaEn(m map[string]any, claves ...string) (map[string]any, bool) {
	for _, clave := range claves {
		siguiente, ok := m[clave].(map[string]any)
		if !ok {
			return nil, false
		}
		m = siguiente
	}
	return m, true
}

// tipoJSON nombra lo que llego en una posicion de la config, para que el error
// hable de la forma del JSON y no de un tipo de Go.
func tipoJSON(v any) string {
	switch v.(type) {
	case map[string]any:
		return "un objeto"
	case []any:
		return "un array"
	case string:
		return "una cadena"
	case float64:
		return "un numero"
	case bool:
		return "un booleano"
	case nil:
		return "null"
	default:
		return fmt.Sprintf("%T", v)
	}
}

// servidorHTTPCaddy es el servidor minimo que se crea cuando no existe: solo
// el array de rutas, vacio. mh no inventa listen a proposito: en que puerto
// escucha Caddy es cosa de la config del homelab, no de un deploy, asi que un
// servidor creado aqui tiene la forma correcta pero no sirve nada hasta que
// esa config diga por donde escucha.
type servidorHTTPCaddy struct {
	Routes []rutaCaddy `json:"routes"`
}

// maxConfigCaddy acota la lectura de la config. La de un homelab son unos
// kilobytes; el limite esta solo para no quedarse leyendo sin fin si al otro
// lado no hay lo que se espera.
const maxConfigCaddy = 8 << 20

// leerConfig trae la config entera con un GET sobre /config/. Se lee la raiz,
// y no el subpath de routes, porque la raiz siempre resuelve: asi la decision
// se toma mirando el JSON y no interpretando como contesta esta version de
// Caddy a un path que no existe.
func (c clienteCaddy) leerConfig() (map[string]any, error) {
	url := c.urlConfig()
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return nil, fmt.Errorf("no se pudo armar la peticion a la API admin de Caddy (%s): %w", url, err)
	}

	resp, err := clienteHTTP.Do(req)
	if err != nil {
		return nil, fmt.Errorf("no se pudo hablar con la API admin de Caddy en %s: %w", c.admin, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, errorDeCaddy(resp, "la lectura de la config")
	}

	crudo, err := io.ReadAll(io.LimitReader(resp.Body, maxConfigCaddy))
	if err != nil {
		return nil, fmt.Errorf("no se pudo leer la config de Caddy desde %s: %w", url, err)
	}

	// Sin config cargada Caddy contesta null, que es un arbol vacio y no un
	// error: de ahi se sale creando el servidor.
	if texto := strings.TrimSpace(string(crudo)); texto == "" || texto == "null" {
		return nil, nil
	}

	var config map[string]any
	if err := json.Unmarshal(crudo, &config); err != nil {
		return nil, fmt.Errorf("la config que devolvio Caddy en %s no es un objeto JSON: %w", url, err)
	}
	return config, nil
}

// errYaExiste marca el 409 de Caddy ("key already exists"), para que
// asegurarFormaDeLasRutas pueda distinguirlo sin mirar el texto del mensaje.
//
// Medido: PUT sobre .../servers/srv0 da 200 la primera vez y 409 con
// {"error":"[...] key already exists: srv0"} la segunda. Un 409 NO se da por
// bueno: solo dice que la clave estaba, no que tenga la forma que hace falta
// (con "routes": null la clave existe y el array sigue sin estar), asi que
// obliga a releer y reclasificar.
var errYaExiste = errors.New("la clave ya existe en la config de Caddy")

// escribir manda un cuerpo JSON a la API admin. queEs es como se nombra lo que
// se estaba escribiendo cuando hay que montar un error.
func (c clienteCaddy) escribir(metodo, url string, cuerpo any, queEs string) error {
	crudo, err := json.Marshal(cuerpo)
	if err != nil {
		return fmt.Errorf("no se pudo serializar %s: %w", queEs, err)
	}

	req, err := http.NewRequest(metodo, url, bytes.NewReader(crudo))
	if err != nil {
		return fmt.Errorf("no se pudo armar la peticion a la API admin de Caddy (%s): %w", url, err)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := clienteHTTP.Do(req)
	if err != nil {
		return fmt.Errorf("no se pudo hablar con la API admin de Caddy en %s: %w", c.admin, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusConflict {
		// Se envuelve el error de verdad, con su motivo, para que quien no
		// trate el 409 como exito siga viendo lo que dijo Caddy.
		return fmt.Errorf("%w: %w", errYaExiste, errorDeCaddy(resp, queEs))
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return errorDeCaddy(resp, queEs)
	}
	return nil
}

// errorDeCaddy arma el error de una respuesta que no es 2xx, sea de la ruta o
// de cualquier otra escritura. Cuando Caddy rechaza algo contesta un JSON con
// el motivo ({"error":"..."}), y ese motivo
// dice bastante mas que el codigo de estado, asi que se propaga. Si el cuerpo
// no es ese JSON no se cae por eso: se mete lo que haya, en una sola linea y
// acotado a maxCuerpoError.
func errorDeCaddy(resp *http.Response, queEs string) error {
	estado := strings.TrimSpace(resp.Status)
	if estado == "" {
		estado = fmt.Sprintf("%d", resp.StatusCode)
	}

	// Se lee un byte mas del limite para poder distinguir un cuerpo que cabe
	// justo de uno que esta cortado.
	crudo, errLectura := io.ReadAll(io.LimitReader(resp.Body, maxCuerpoError+1))
	if errLectura != nil && len(crudo) == 0 {
		return fmt.Errorf("Caddy rechazo %s (%s) y no se pudo leer el cuerpo: %w", queEs, estado, errLectura)
	}

	var cuerpo struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(crudo, &cuerpo); err == nil && strings.TrimSpace(cuerpo.Error) != "" {
		return fmt.Errorf("Caddy rechazo %s (%s): %s", queEs, estado, enUnaLinea(cuerpo.Error))
	}

	texto := enUnaLinea(string(crudo))
	if texto == "" {
		return fmt.Errorf("Caddy rechazo %s (%s) sin dar motivo", queEs, estado)
	}
	return fmt.Errorf("Caddy rechazo %s (%s), respuesta inesperada: %s", queEs, estado, texto)
}

// enUnaLinea aplasta los espacios de un texto y lo acota a maxCuerpoError,
// marcando el corte. Cortar por bytes puede caer en medio de un rune, asi que
// se retrocede hasta el principio del rune para no dejar basura.
func enUnaLinea(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) <= maxCuerpoError {
		return s
	}
	corte := maxCuerpoError
	for corte > 0 && !utf8.RuneStart(s[corte]) {
		corte--
	}
	return s[:corte] + "... (cortado)"
}

// --- MH-15: la ruta <app>.<base> -> 127.0.0.1:<puerto> -------------------

// dominioBasePorDefecto es el dominio del que cuelgan las apps. Se puede
// cambiar con --base-domain o con MH_BASE_DOMAIN.
const dominioBasePorDefecto = "juanrz24.dev"

// hostsReservadosPorDefecto son los nombres de un nivel que ya estan en uso en
// el homelab: el sitio que sirve nginx y la app de tareas. La lista se puede
// cambiar con --reserved-hosts o con MH_RESERVED_HOSTS.
var hostsReservadosPorDefecto = []string{
	"juanrz24.dev",
	"www.juanrz24.dev",
	"orbit.juanrz24.dev",
}

// hostDeApp arma el host de la app, APLANADO A UN SOLO NIVEL: es
// <app>.<base>, nunca <app>.apps.<base>.
//
// El motivo esta medido, no es una preferencia: el Universal SSL de Cloudflare
// cubre juanrz24.dev y *.juanrz24.dev, pero no un comodin de segundo nivel.
// Por HTTPS, un host bajo *.apps.juanrz24.dev no llega ni a negociar el
// handshake (curl sale con 35), mientras que orbit.juanrz24.dev va bien. Con
// un solo nivel hay candado sin pagar el Advanced Certificate Manager.
func hostDeApp(app, base string) string {
	return strings.ToLower(app) + "." + strings.ToLower(strings.TrimPrefix(base, "."))
}

// idRutaDeApp es el `@id` con el que queda bautizada la ruta en Caddy.
func idRutaDeApp(app string) string {
	return "mh-" + strings.ToLower(app)
}

// rutaDeApp arma la ruta que manda <app>.<base> al contenedor, que escucha en
// loopback.
//
// El @id (mh-<app>) se deja puesto a proposito: es lo que permitira direccionar
// esta ruta despues sin saber su posicion en el array, y es la pieza con la que
// MH-19 podra reemplazarla al redesplegar en vez de duplicarla. MH-19 no se
// implementa aqui, solo se deja el @id.
func rutaDeApp(app, host, destino string) rutaCaddy {
	return rutaCaddy{
		ID:    idRutaDeApp(app),
		Match: []coincidenciaCaddy{{Host: []string{host}}},
		Handle: []manejadorCaddy{{
			Handler:   "reverse_proxy",
			Upstreams: []upstreamCaddy{{Dial: destino}},
		}},
		Terminal: true,
	}
}

// parsearHostsReservados lee la lista separada por comas de --reserved-hosts o
// de MH_RESERVED_HOSTS. Los huecos vacios se tiran, para que una lista escrita
// con espacios o con una coma de mas no cuente como un host llamado "".
func parsearHostsReservados(valor string) []string {
	var hosts []string
	for _, h := range strings.Split(valor, ",") {
		h = strings.ToLower(strings.TrimSpace(h))
		if h != "" {
			hosts = append(hosts, h)
		}
	}
	return hosts
}

// comprobarHostReservado falla si el host que pide este deploy ya esta tomado.
// Un nombre reservado NO se publica encima: la ruta nueva iria al principio del
// array y le robaria el trafico al sitio que ya responde ahi.
func comprobarHostReservado(host string, reservados []string) error {
	for _, r := range reservados {
		if strings.EqualFold(r, host) {
			return fmt.Errorf("el host %s esta reservado: ya hay algo sirviendo ahi, "+
				"elige otro nombre para la app", host)
		}
	}
	return nil
}

// comprobarProtocoloRuteable rechaza publicar una ruta para un puerto que no es
// tcp. No es que el dato este mal escrito: es una limitacion del proxy. mh solo
// publica rutas HTTP, y Caddy habla HTTP sobre tcp, asi que un upstream udp no
// puede servir la ruta por mucho que el contenedor funcione.
//
// Se comprueba justo despues de inspeccionar la imagen, que es cuando se sabe
// el protocolo, y antes de docker create y start, para no dejar arriba un
// contenedor que nadie va a rutear. MH-13 sigue sabiendo publicar udp en
// loopback: eso no se toca, lo unico que se rechaza es la ruta de Caddy.
func comprobarProtocoloRuteable(p puertoExpuesto) error {
	if p.protocolo == "tcp" {
		return nil
	}
	return fmt.Errorf("el puerto de la app es %s y mh solo publica rutas HTTP sobre tcp: "+
		"un puerto %s se puede desplegar, pero no se puede exponer por Caddy, "+
		"asi que no se arranca nada; publicalo a mano o expon la app en tcp",
		p, p.protocolo)
}
