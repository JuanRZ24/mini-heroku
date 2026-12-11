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
	"net/http/httptest"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"unicode/utf8"
)

// --- MH-12: parseo de --port en los dos ordenes --------------------------

func TestParsearDeploy(t *testing.T) {
	casos := []struct {
		nombre     string
		args       []string
		repo       string
		puerto     int
		puertoDado bool
	}{
		{
			nombre:     "solo repo",
			args:       []string{"https://github.com/juanrz24/app.git"},
			repo:       "https://github.com/juanrz24/app.git",
			puerto:     0,
			puertoDado: false,
		},
		{
			nombre:     "bandera antes del repo",
			args:       []string{"--port", "8080", "https://github.com/juanrz24/app.git"},
			repo:       "https://github.com/juanrz24/app.git",
			puerto:     8080,
			puertoDado: true,
		},
		{
			nombre:     "bandera despues del repo",
			args:       []string{"https://github.com/juanrz24/app.git", "--port", "8080"},
			repo:       "https://github.com/juanrz24/app.git",
			puerto:     8080,
			puertoDado: true,
		},
		{
			nombre:     "bandera con igual antes del repo",
			args:       []string{"--port=3000", "app"},
			repo:       "app",
			puerto:     3000,
			puertoDado: true,
		},
		{
			nombre:     "bandera con igual despues del repo",
			args:       []string{"app", "--port=3000"},
			repo:       "app",
			puerto:     3000,
			puertoDado: true,
		},
		{
			nombre:     "una sola raya tambien vale",
			args:       []string{"app", "-port", "9000"},
			repo:       "app",
			puerto:     9000,
			puertoDado: true,
		},
		{
			nombre:     "puerto limite alto",
			args:       []string{"app", "--port", "65535"},
			repo:       "app",
			puerto:     65535,
			puertoDado: true,
		},
	}

	for _, c := range casos {
		t.Run(c.nombre, func(t *testing.T) {
			o, err := parsearDeploy(c.args)
			if err != nil {
				t.Fatalf("parsearDeploy(%q) dio error: %v", c.args, err)
			}
			if o.repo != c.repo {
				t.Errorf("repo = %q, se esperaba %q", o.repo, c.repo)
			}
			if o.puerto != c.puerto {
				t.Errorf("puerto = %d, se esperaba %d", o.puerto, c.puerto)
			}
			if o.puertoDado != c.puertoDado {
				t.Errorf("puertoDado = %v, se esperaba %v", o.puertoDado, c.puertoDado)
			}
		})
	}
}

func TestParsearDeployErrores(t *testing.T) {
	casos := []struct {
		nombre   string
		args     []string
		contiene string
	}{
		{
			nombre:   "sin repo",
			args:     []string{},
			contiene: "falta el repo",
		},
		{
			nombre:   "solo bandera, sin repo",
			args:     []string{"--port", "8080"},
			contiene: "falta el repo",
		},
		{
			nombre:   "dos repos",
			args:     []string{"app", "otra-app"},
			contiene: "un solo repo",
		},
		{
			nombre:   "puerto no numerico",
			args:     []string{"app", "--port", "ocho"},
			contiene: "argumentos invalidos",
		},
		{
			nombre:   "bandera desconocida",
			args:     []string{"app", "--nombre", "x"},
			contiene: "argumentos invalidos",
		},
		{
			nombre:   "puerto fuera de rango",
			args:     []string{"app", "--port", "70000"},
			contiene: "fuera de rango",
		},
		{
			nombre:   "puerto negativo",
			args:     []string{"app", "--port", "-1"},
			contiene: "fuera de rango",
		},
		{
			// 0 es el valor por defecto de la bandera, pero pasarlo a mano es
			// invalido: no puede colarse como "no me pasaron --port".
			nombre:   "puerto cero explicito",
			args:     []string{"app", "--port", "0"},
			contiene: "fuera de rango",
		},
		{
			nombre:   "puerto cero explicito con igual",
			args:     []string{"--port=0", "app"},
			contiene: "fuera de rango",
		},
	}

	for _, c := range casos {
		t.Run(c.nombre, func(t *testing.T) {
			_, err := parsearDeploy(c.args)
			if err == nil {
				t.Fatalf("parsearDeploy(%q) no dio error", c.args)
			}
			if !strings.Contains(err.Error(), c.contiene) {
				t.Errorf("error = %q, se esperaba que contuviera %q", err, c.contiene)
			}
		})
	}
}

// Una bandera desconocida no se puede ignorar en silencio: ese fue el tropiezo
// original con el paquete flag.
func TestParsearDeployNoIgnoraBanderaDetrasDelRepo(t *testing.T) {
	if _, err := parsearDeploy([]string{"app", "--desconocida"}); err == nil {
		t.Fatal("una bandera desconocida detras del repo deberia fallar, no ignorarse")
	}
}

// --- MH-12: ExposedPorts -> puerto del contenedor ------------------------

func TestParsearPuertosExpuestos(t *testing.T) {
	casos := []struct {
		nombre   string
		salida   string
		esperado []puertoExpuesto
	}{
		{
			nombre:   "ninguno (null)",
			salida:   "null\n",
			esperado: nil,
		},
		{
			nombre:   "ninguno (objeto vacio)",
			salida:   "{}\n",
			esperado: nil,
		},
		{
			nombre:   "salida vacia",
			salida:   "   \n",
			esperado: nil,
		},
		{
			nombre:   "uno",
			salida:   `{"8080/tcp":{}}` + "\n",
			esperado: []puertoExpuesto{{numero: 8080, protocolo: "tcp"}},
		},
		{
			nombre: "varios, ordenados por numero",
			salida: `{"9090/tcp":{},"8080/tcp":{}}`,
			esperado: []puertoExpuesto{
				{numero: 8080, protocolo: "tcp"},
				{numero: 9090, protocolo: "tcp"},
			},
		},
		{
			nombre:   "udp",
			salida:   `{"53/udp":{}}`,
			esperado: []puertoExpuesto{{numero: 53, protocolo: "udp"}},
		},
		{
			nombre:   "sin protocolo es tcp",
			salida:   `{"8080":{}}`,
			esperado: []puertoExpuesto{{numero: 8080, protocolo: "tcp"}},
		},
		{
			nombre: "mismo numero, dos protocolos",
			salida: `{"8080/udp":{},"8080/tcp":{}}`,
			esperado: []puertoExpuesto{
				{numero: 8080, protocolo: "tcp"},
				{numero: 8080, protocolo: "udp"},
			},
		},
	}

	for _, c := range casos {
		t.Run(c.nombre, func(t *testing.T) {
			puertos, err := parsearPuertosExpuestos(c.salida)
			if err != nil {
				t.Fatalf("parsearPuertosExpuestos(%q) dio error: %v", c.salida, err)
			}
			if len(puertos) != len(c.esperado) {
				t.Fatalf("puertos = %v, se esperaba %v", puertos, c.esperado)
			}
			for i := range puertos {
				if puertos[i] != c.esperado[i] {
					t.Errorf("puertos[%d] = %v, se esperaba %v", i, puertos[i], c.esperado[i])
				}
			}
		})
	}
}

func TestParsearPuertosExpuestosInvalido(t *testing.T) {
	casos := []string{
		`{"abc/tcp":{}}`,
		`{"/tcp":{}}`,
		`{"99999/tcp":{}}`,
		`{"0/tcp":{}}`,
		`no es json`,
	}

	for _, salida := range casos {
		t.Run(salida, func(t *testing.T) {
			if _, err := parsearPuertosExpuestos(salida); err == nil {
				t.Fatalf("parsearPuertosExpuestos(%q) no dio error", salida)
			}
		})
	}
}

func TestDecidirPuertoContenedor(t *testing.T) {
	uno := []puertoExpuesto{{numero: 8080, protocolo: "tcp"}}
	varios := []puertoExpuesto{
		{numero: 8080, protocolo: "tcp"},
		{numero: 9090, protocolo: "tcp"},
	}

	t.Run("uno expuesto, sin bandera", func(t *testing.T) {
		p, err := decidirPuertoContenedor(uno, 0, false)
		if err != nil {
			t.Fatalf("error inesperado: %v", err)
		}
		if p != uno[0] {
			t.Errorf("p = %v, se esperaba %v", p, uno[0])
		}
	})

	t.Run("ninguno expuesto, con bandera", func(t *testing.T) {
		p, err := decidirPuertoContenedor(nil, 3000, true)
		if err != nil {
			t.Fatalf("error inesperado: %v", err)
		}
		if p.numero != 3000 || p.protocolo != "tcp" {
			t.Errorf("p = %v, se esperaba 3000/tcp", p)
		}
	})

	t.Run("ninguno expuesto, sin bandera, pide --port", func(t *testing.T) {
		_, err := decidirPuertoContenedor(nil, 0, false)
		if err == nil {
			t.Fatal("se esperaba un error")
		}
		if !strings.Contains(err.Error(), "--port") {
			t.Errorf("error = %q, deberia pedir --port", err)
		}
	})

	t.Run("varios expuestos, sin bandera, pide --port sin adivinar", func(t *testing.T) {
		_, err := decidirPuertoContenedor(varios, 0, false)
		if err == nil {
			t.Fatal("se esperaba un error, no adivinar un puerto")
		}
		if !strings.Contains(err.Error(), "--port") {
			t.Errorf("error = %q, deberia pedir --port", err)
		}
		// El mensaje nombra los candidatos para que se vea que hay que elegir.
		for _, p := range varios {
			if !strings.Contains(err.Error(), p.String()) {
				t.Errorf("error = %q, deberia nombrar %v", err, p)
			}
		}
	})

	t.Run("la bandera gana al EXPOSE unico", func(t *testing.T) {
		p, err := decidirPuertoContenedor(uno, 3000, true)
		if err != nil {
			t.Fatalf("error inesperado: %v", err)
		}
		if p.numero != 3000 {
			t.Errorf("p = %v, --port explicito deberia ganar", p)
		}
	})

	t.Run("la bandera gana a varios EXPOSE", func(t *testing.T) {
		p, err := decidirPuertoContenedor(varios, 9090, true)
		if err != nil {
			t.Fatalf("error inesperado: %v", err)
		}
		if p.numero != 9090 {
			t.Errorf("p = %v, --port explicito deberia ganar", p)
		}
	})

	t.Run("bandera fuera de rango", func(t *testing.T) {
		if _, err := decidirPuertoContenedor(uno, 70000, true); err == nil {
			t.Fatal("se esperaba un error por puerto fuera de rango")
		}
	})

	t.Run("la bandera respeta el protocolo declarado", func(t *testing.T) {
		mixto := []puertoExpuesto{
			{numero: 53, protocolo: "udp"},
			{numero: 8080, protocolo: "tcp"},
		}
		// --port 53 sobre una imagen que declara 53/udp tiene que publicar
		// udp: con tcp no habria nada escuchando dentro.
		p, err := decidirPuertoContenedor(mixto, 53, true)
		if err != nil {
			t.Fatalf("error inesperado: %v", err)
		}
		if p.numero != 53 || p.protocolo != "udp" {
			t.Errorf("p = %v, se esperaba 53/udp", p)
		}

		p, err = decidirPuertoContenedor(mixto, 8080, true)
		if err != nil {
			t.Fatalf("error inesperado: %v", err)
		}
		if p.numero != 8080 || p.protocolo != "tcp" {
			t.Errorf("p = %v, se esperaba 8080/tcp", p)
		}
	})

	t.Run("sin declaracion que case, tcp por defecto", func(t *testing.T) {
		for _, expuestos := range [][]puertoExpuesto{nil, uno, varios} {
			p, err := decidirPuertoContenedor(expuestos, 3000, true)
			if err != nil {
				t.Fatalf("error inesperado: %v", err)
			}
			if p.numero != 3000 || p.protocolo != "tcp" {
				t.Errorf("p = %v, se esperaba 3000/tcp", p)
			}
		}
	})

	t.Run("mismo numero en varios protocolos, no adivina", func(t *testing.T) {
		ambiguo := []puertoExpuesto{
			{numero: 8080, protocolo: "tcp"},
			{numero: 8080, protocolo: "udp"},
		}
		_, err := decidirPuertoContenedor(ambiguo, 8080, true)
		if err == nil {
			t.Fatal("se esperaba un error, no elegir un protocolo a dedo")
		}
		for _, p := range ambiguo {
			if !strings.Contains(err.Error(), p.String()) {
				t.Errorf("error = %q, deberia nombrar %v", err, p)
			}
		}
	})

	t.Run("bandera 0 explicita no cae al EXPOSE", func(t *testing.T) {
		if _, err := decidirPuertoContenedor(uno, 0, true); err == nil {
			t.Fatal("un --port 0 explicito deberia fallar, no usar el EXPOSE")
		}
	})
}

// --- MH-13: eleccion de puerto libre ------------------------------------

// esDireccionEnUso dice si el fallo de net.Listen es "la direccion ya esta en
// uso". No vale con errors.Is(err, syscall.EADDRINUSE) a secas: en Windows el
// errno que llega es WSAEADDRINUSE (10048) y no coincide con syscall.EADDRINUSE,
// asi que se comprueban los dos y el test vale igual en Windows y en Linux.
const wsaEAddrInUse = syscall.Errno(10048)

func esDireccionEnUso(err error) bool {
	if errors.Is(err, syscall.EADDRINUSE) {
		return true
	}
	var errno syscall.Errno
	return errors.As(err, &errno) && errno == wsaEAddrInUse
}

// escucharEn vuelve a coger el puerto por el protocolo dado, para comprobar
// que puertoLibreDe de verdad lo solto.
func escucharEn(protocolo string, puerto int) (io.Closer, error) {
	dir := fmt.Sprintf("127.0.0.1:%d", puerto)
	if protocolo == "udp" {
		return net.ListenPacket("udp", dir)
	}
	return net.Listen("tcp", dir)
}

// TestPuertoLibreDe comprueba, por protocolo, que el puerto se pide y se suelta
// de verdad: se vuelve a coger por el MISMO protocolo que se sondeo. Un sondeo
// en tcp no probaria nada de un deploy udp, que es justo el fallo que arregla.
func TestPuertoLibreDe(t *testing.T) {
	for _, protocolo := range []string{"tcp", "udp"} {
		t.Run(protocolo, func(t *testing.T) {
			// puertoLibreDe suelta el puerto antes de devolverlo, asi que otro
			// proceso puede cogerlo antes de que lo reusemos. Esa carrera no es
			// un fallo del helper: se reintenta un numero acotado de veces y
			// solo se tolera "direccion en uso".
			const intentos = 10

			var ultimo error
			for i := 0; i < intentos; i++ {
				dir, err := puertoLibreDe(protocolo)
				if err != nil {
					t.Fatalf("puertoLibreDe(%q) dio error: %v", protocolo, err)
				}
				if !puertoValido(int(dir.Port())) {
					t.Fatalf("puertoLibreDe(%q) = %v, puerto fuera de rango", protocolo, dir)
				}

				c, err := escucharEn(protocolo, int(dir.Port()))
				if err == nil {
					c.Close()
					return
				}
				if !esDireccionEnUso(err) {
					t.Fatalf("el puerto %v no se pudo reusar en %s: %v", dir, protocolo, err)
				}
				ultimo = err
			}

			t.Fatalf("puertoLibreDe(%q) devolvio un puerto cogido en %d intentos seguidos; ultimo error: %v",
				protocolo, intentos, ultimo)
		})
	}
}

// TestPuertoLibreDeSoloLoopback observa la propiedad sobre lo que devuelve
// puertoLibreDe, no sobre un listener que monte el propio test: si la funcion
// atase 0.0.0.0:0, este test se pondria rojo.
func TestPuertoLibreDeSoloLoopback(t *testing.T) {
	for _, protocolo := range []string{"tcp", "udp"} {
		t.Run(protocolo, func(t *testing.T) {
			dir, err := puertoLibreDe(protocolo)
			if err != nil {
				t.Fatalf("puertoLibreDe(%q) dio error: %v", protocolo, err)
			}
			if !dir.Addr().IsLoopback() {
				t.Errorf("direccion = %v, se esperaba loopback: al exterior se sale por Caddy", dir)
			}
			if dir.Addr().IsUnspecified() {
				t.Errorf("direccion = %v, no se puede atar a todas las interfaces", dir)
			}
		})
	}
}

// El sondeo udp tiene que mirar el espacio de puertos udp, que es independiente
// del de tcp: un numero cogido en udp puede seguir libre en tcp.
func TestPuertoLibreDeUsaElEspacioDelProtocolo(t *testing.T) {
	c, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("no se pudo ocupar un puerto udp: %v", err)
	}
	defer c.Close()
	ocupadoUDP := c.LocalAddr().(*net.UDPAddr).Port

	// El mismo numero sigue libre en tcp: por eso sondear en tcp no sirve para
	// un deploy udp.
	l, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", ocupadoUDP))
	if err != nil {
		t.Skipf("el puerto %d tambien estaba cogido en tcp, no se puede demostrar aqui", ocupadoUDP)
	}
	l.Close()

	// Y el sondeo udp nunca devuelve el que esta cogido en udp.
	for i := 0; i < 20; i++ {
		dir, err := puertoLibreDe("udp")
		if err != nil {
			t.Fatalf("puertoLibreDe(\"udp\") dio error: %v", err)
		}
		if int(dir.Port()) == ocupadoUDP {
			t.Fatalf("puertoLibreDe(\"udp\") devolvio %d, que esta cogido en udp", ocupadoUDP)
		}
	}
}

func TestPuertoLibreProtocoloDesconocido(t *testing.T) {
	for _, protocolo := range []string{"", "sctp", "TCP"} {
		if _, err := puertoLibreDe(protocolo); err == nil {
			t.Errorf("puertoLibreDe(%q) no dio error", protocolo)
		}
	}
}

func TestPuertoLibreDevuelveSoloElNumero(t *testing.T) {
	puerto, err := puertoLibre("tcp")
	if err != nil {
		t.Fatalf("puertoLibre(\"tcp\") dio error: %v", err)
	}
	if !puertoValido(puerto) {
		t.Errorf("puertoLibre(\"tcp\") = %d, fuera de rango", puerto)
	}
	if _, err := puertoLibre("sctp"); err == nil {
		t.Error("puertoLibre(\"sctp\") no dio error")
	}
}

func TestDireccionDeRechazaLoInesperado(t *testing.T) {
	if _, err := direccionDe(&net.UnixAddr{Name: "/tmp/x", Net: "unix"}); err == nil {
		t.Error("direccionDe con una direccion unix no dio error")
	}
}

func TestArrancarConReintentosPrimerIntento(t *testing.T) {
	llamadas := 0
	id, puerto, err := arrancarConReintentos(3,
		func() (int, error) { return 40000, nil },
		func(p int) (string, error) {
			llamadas++
			return "abc123", nil
		},
	)
	if err != nil {
		t.Fatalf("error inesperado: %v", err)
	}
	if id != "abc123" || puerto != 40000 {
		t.Errorf("id/puerto = %q/%d, se esperaba abc123/40000", id, puerto)
	}
	if llamadas != 1 {
		t.Errorf("llamadas = %d, se esperaba 1", llamadas)
	}
}

func TestArrancarConReintentosReintentaSiEstaOcupado(t *testing.T) {
	puertos := []int{40000, 40001, 40002}
	i := 0
	intentos := 0

	id, puerto, err := arrancarConReintentos(5,
		func() (int, error) {
			p := puertos[i]
			i++
			return p, nil
		},
		func(p int) (string, error) {
			intentos++
			if p != 40002 {
				return "", errors.New("docker: Bind for 127.0.0.1:40000 failed: port is already allocated")
			}
			return "def456", nil
		},
	)
	if err != nil {
		t.Fatalf("error inesperado: %v", err)
	}
	if id != "def456" || puerto != 40002 {
		t.Errorf("id/puerto = %q/%d, se esperaba def456/40002", id, puerto)
	}
	if intentos != 3 {
		t.Errorf("intentos = %d, se esperaba 3", intentos)
	}
}

func TestArrancarConReintentosLimite(t *testing.T) {
	intentos := 0
	_, _, err := arrancarConReintentos(4,
		func() (int, error) { return 40000, nil },
		func(p int) (string, error) {
			intentos++
			return "", errors.New("port is already allocated")
		},
	)
	if err == nil {
		t.Fatal("se esperaba un error al agotar los intentos")
	}
	if intentos != 4 {
		t.Errorf("intentos = %d, se esperaba 4", intentos)
	}
	if !strings.Contains(err.Error(), "4 intentos") {
		t.Errorf("error = %q, deberia nombrar el limite de intentos", err)
	}
}

func TestArrancarConReintentosNoReintentaOtrosErrores(t *testing.T) {
	intentos := 0
	_, _, err := arrancarConReintentos(5,
		func() (int, error) { return 40000, nil },
		func(p int) (string, error) {
			intentos++
			return "", errors.New("docker: no such image mh/app:abc")
		},
	)
	if err == nil {
		t.Fatal("se esperaba un error")
	}
	if intentos != 1 {
		t.Errorf("intentos = %d, un error que no es de puerto ocupado no se reintenta", intentos)
	}
}

func TestArrancarConReintentosErrorAlPedirPuerto(t *testing.T) {
	_, _, err := arrancarConReintentos(3,
		func() (int, error) { return 0, errors.New("sin puertos") },
		func(p int) (string, error) {
			t.Fatal("no deberia llegar a arrancar")
			return "", nil
		},
	)
	if err == nil {
		t.Fatal("se esperaba un error")
	}
}

func TestEsPuertoOcupado(t *testing.T) {
	ocupados := []string{
		"docker: Error response from daemon: driver failed programming external connectivity on endpoint x: Bind for 127.0.0.1:40000 failed: port is already allocated",
		"listen tcp 127.0.0.1:40000: bind: address already in use",
		"bind: Only one usage of each socket address is normally permitted",
		"Ports are not available: exposing port TCP 127.0.0.1:40000",
	}
	for _, texto := range ocupados {
		if !esPuertoOcupado(errors.New(texto)) {
			t.Errorf("esPuertoOcupado(%q) = false, se esperaba true", texto)
		}
	}

	// Un fallo de permisos al publicar no es un puerto ocupado: reintentar con
	// otro puerto no lo arregla y el mensaje final no debe decir "se ocupo".
	otros := []string{
		"docker: no such image",
		"Cannot connect to the Docker daemon",
		"",
		"Ports are not available: exposing port TCP 127.0.0.1:40000 -> 0.0.0.0:0: " +
			"listen tcp 127.0.0.1:40000: bind: An attempt was made to access a socket " +
			"in a way forbidden by its access permissions.",
		"Error response from daemon: driver failed programming external connectivity: permission denied",
		"bind: operation not permitted",
	}
	for _, texto := range otros {
		if esPuertoOcupado(errors.New(texto)) {
			t.Errorf("esPuertoOcupado(%q) = true, se esperaba false", texto)
		}
	}
	if esPuertoOcupado(nil) {
		t.Error("esPuertoOcupado(nil) = true, se esperaba false")
	}

	// Un error marcado como no reintentable no cuenta como puerto ocupado,
	// aunque su texto lo parezca.
	marcado := errorNoReintentable{errors.New("port is already allocated")}
	if esPuertoOcupado(marcado) {
		t.Error("esPuertoOcupado(errorNoReintentable{...}) = true, se esperaba false")
	}
	if !strings.Contains(marcado.Error(), "port is already allocated") {
		t.Errorf("errorNoReintentable.Error() = %q, deberia conservar el texto original", marcado)
	}
	if !errors.Is(marcado, marcado.err) {
		t.Error("errorNoReintentable deberia desenvolver al error original")
	}
}

// Si no se pudo borrar el contenedor del intento fallido, no se reintenta:
// cada vuelta mas dejaria otro contenedor creado y sin borrar.
func TestArrancarConReintentosNoReintentaSiFallaLaLimpieza(t *testing.T) {
	intentos := 0
	_, _, err := arrancarConReintentos(5,
		func() (int, error) { return 40000, nil },
		func(p int) (string, error) {
			intentos++
			return "", errorNoReintentable{errors.New(
				"docker start abc123456789 fallo: port is already allocated " +
					"(y no se pudo borrar el contenedor, no se reintenta: docker rm fallo)")}
		},
	)
	if err == nil {
		t.Fatal("se esperaba un error")
	}
	if intentos != 1 {
		t.Errorf("intentos = %d, se esperaba 1: sin limpieza no se reintenta", intentos)
	}
}

// El mensaje de agotamiento no debe afirmar que el puerto estuviera ocupado:
// "ports are not available" entra en el reintento sin probarlo por si solo.
func TestArrancarConReintentosMensajeDeAgotamientoNoAfirmaOcupado(t *testing.T) {
	_, _, err := arrancarConReintentos(3,
		func() (int, error) { return 40000, nil },
		func(p int) (string, error) {
			return "", errors.New("Ports are not available: exposing port TCP 127.0.0.1:40000")
		},
	)
	if err == nil {
		t.Fatal("se esperaba un error")
	}
	if strings.Contains(err.Error(), "se ocupo") {
		t.Errorf("error = %q, no deberia afirmar que el puerto se ocupo", err)
	}
	if !strings.Contains(err.Error(), "3 intentos") {
		t.Errorf("error = %q, deberia nombrar el limite de intentos", err)
	}
	if !strings.Contains(err.Error(), "Ports are not available") {
		t.Errorf("error = %q, deberia conservar el ultimo error de Docker", err)
	}
}

// --- varios -------------------------------------------------------------

func TestNombreImagen(t *testing.T) {
	casos := []struct {
		repo     string
		sha      string
		esperado string
	}{
		{"https://github.com/juanrz24/Mi-App.git", "abc123", "mh/mi-app:abc123"},
		{"https://github.com/juanrz24/app", "def456", "mh/app:def456"},
	}
	for _, c := range casos {
		if got := nombreImagen(c.repo, c.sha); got != c.esperado {
			t.Errorf("nombreImagen(%q, %q) = %q, se esperaba %q", c.repo, c.sha, got, c.esperado)
		}
	}
}

func TestArrancarConReintentosNoReintentaSinPermiso(t *testing.T) {
	intentos := 0
	_, _, err := arrancarConReintentos(5,
		func() (int, error) { return 40000, nil },
		func(p int) (string, error) {
			intentos++
			return "", errors.New("Ports are not available: exposing port TCP 127.0.0.1:40000 -> 0.0.0.0:0: " +
				"listen tcp 127.0.0.1:40000: bind: An attempt was made to access a socket " +
				"in a way forbidden by its access permissions.")
		},
	)
	if err == nil {
		t.Fatal("se esperaba un error")
	}
	if intentos != 1 {
		t.Errorf("intentos = %d, un fallo de permisos no se reintenta", intentos)
	}
	if strings.Contains(err.Error(), "se ocupo cada vez") {
		t.Errorf("error = %q, no deberia decir que el puerto se ocupo", err)
	}
}

func TestEspecificacionPublicacionSoloLoopback(t *testing.T) {
	casos := []struct {
		puertoHost int
		contenedor puertoExpuesto
		esperado   string
	}{
		{49213, puertoExpuesto{numero: 8080, protocolo: "tcp"}, "127.0.0.1:49213:8080/tcp"},
		{51000, puertoExpuesto{numero: 53, protocolo: "udp"}, "127.0.0.1:51000:53/udp"},
	}
	for _, c := range casos {
		got := especificacionPublicacion(c.puertoHost, c.contenedor)
		if got != c.esperado {
			t.Errorf("especificacionPublicacion(%d, %v) = %q, se esperaba %q",
				c.puertoHost, c.contenedor, got, c.esperado)
		}
		// Nunca se publica en todas las interfaces: al exterior se sale por Caddy.
		if strings.HasPrefix(got, "0.0.0.0") || !strings.HasPrefix(got, "127.0.0.1:") {
			t.Errorf("especificacionPublicacion dio %q, debe publicar solo en loopback", got)
		}
	}
}

func TestIdCorto(t *testing.T) {
	casos := map[string]string{
		"4f1b2c3d4e5f6a7b8c9d0e1f": "4f1b2c3d4e5f",
		"abc":                      "abc",
		"":                         "",
	}
	for entrada, esperado := range casos {
		if got := idCorto(entrada); got != esperado {
			t.Errorf("idCorto(%q) = %q, se esperaba %q", entrada, got, esperado)
		}
	}
}

// --- (3) git clone: inyeccion de opciones -------------------------------

// argumentosClone tiene que llevar `--` antes del repo. Sin el, git lee una
// cadena que empieza por `-` como opcion: medido con git, `git clone --depth 1
// '--upload-pack=touch x' ./empty` se come la cadena como bandera y toma
// ./empty como repositorio.
func TestArgumentosCloneLlevanElSeparador(t *testing.T) {
	args := argumentosClone("https://github.com/juanrz24/app.git", "/tmp/mh-123")

	i := -1
	for n, a := range args {
		if a == "--" {
			i = n
			break
		}
	}
	if i < 0 {
		t.Fatalf("argumentosClone = %q, falta el separador --", args)
	}

	repo := args[len(args)-2]
	ruta := args[len(args)-1]
	if repo != "https://github.com/juanrz24/app.git" || ruta != "/tmp/mh-123" {
		t.Errorf("argumentosClone = %q, el repo y la ruta deben ir al final", args)
	}
	if i >= len(args)-2 {
		t.Errorf("argumentosClone = %q, el -- debe ir antes del repo", args)
	}
	if args[0] != "clone" {
		t.Errorf("argumentosClone = %q, deberia empezar por clone", args)
	}
}

// Y aparte del `--`, un repo que empieza por `-` se rechaza al parsear.
func TestParsearDeployRechazaRepoConGuion(t *testing.T) {
	casos := [][]string{
		{"--", "--upload-pack=touch x"},
		{"--", "-u"},
		{"--", "--depth=99"},
	}
	for _, args := range casos {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			o, err := parsearDeploy(args)
			if err == nil {
				t.Fatalf("parsearDeploy(%q) acepto el repo %q", args, o.repo)
			}
			if !strings.Contains(err.Error(), "empieza por '-'") {
				t.Errorf("error = %q, deberia explicar que el repo empieza por '-'", err)
			}
		})
	}
}

func TestParsearDeployAceptaRepoNormal(t *testing.T) {
	for _, repo := range []string{
		"https://github.com/juanrz24/app.git",
		"git@github.com:juanrz24/app.git",
		"./app",
		"/srv/app",
	} {
		o, err := parsearDeploy([]string{repo})
		if err != nil {
			t.Errorf("parsearDeploy(%q) dio error: %v", repo, err)
			continue
		}
		if o.repo != repo {
			t.Errorf("repo = %q, se esperaba %q", o.repo, repo)
		}
	}
}

// --- (4) salida de stdout ------------------------------------------------

func TestLineasSalida(t *testing.T) {
	casos := []struct {
		nombre     string
		contenedor puertoExpuesto
		protocolo  string
	}{
		{"tcp", puertoExpuesto{numero: 8080, protocolo: "tcp"}, "tcp"},
		{"udp", puertoExpuesto{numero: 53, protocolo: "udp"}, "udp"},
	}

	for _, c := range casos {
		t.Run(c.nombre, func(t *testing.T) {
			lineas := lineasSalida("mh/app:9f2c1ab", "4f1b2c3d4e5f6a7b", 49213, c.contenedor,
				"app.juanrz24.dev")

			// Formato clave=valor, una por linea, parseable sin esfuerzo.
			valores := map[string]string{}
			for _, l := range lineas {
				clave, valor, ok := strings.Cut(l, "=")
				if !ok {
					t.Fatalf("la linea %q no es clave=valor", l)
				}
				if clave == "" || strings.ContainsAny(clave, " \t") {
					t.Errorf("clave invalida en %q", l)
				}
				if _, repetida := valores[clave]; repetida {
					t.Errorf("clave %q repetida", clave)
				}
				valores[clave] = valor
			}

			esperado := map[string]string{
				"image":          "mh/app:9f2c1ab",
				"container_id":   "4f1b2c3d4e5f6a7b",
				"host_port":      "49213",
				"container_port": fmt.Sprintf("%d", c.contenedor.numero),
				"protocol":       c.protocolo,
				"address":        "127.0.0.1:49213",
				"host":           "app.juanrz24.dev",
				"url":            "https://app.juanrz24.dev",
			}
			if len(valores) != len(esperado) {
				t.Errorf("claves = %v, se esperaban %d", valores, len(esperado))
			}
			for clave, quiero := range esperado {
				if valores[clave] != quiero {
					t.Errorf("%s = %q, se esperaba %q", clave, valores[clave], quiero)
				}
			}
		})
	}
}

// Sin protocol, MH-15 no puede distinguir container_port=53 tcp de udp.
func TestLineasSalidaDistingueProtocolo(t *testing.T) {
	tcp := strings.Join(lineasSalida("i", "id", 1, puertoExpuesto{numero: 53, protocolo: "tcp"}, "h"), "\n")
	udp := strings.Join(lineasSalida("i", "id", 1, puertoExpuesto{numero: 53, protocolo: "udp"}, "h"), "\n")
	if tcp == udp {
		t.Error("la salida de 53/tcp y 53/udp es identica: falta protocol=")
	}
}

// --- (5) --help ----------------------------------------------------------

func TestParsearDeployAyuda(t *testing.T) {
	for _, args := range [][]string{
		{"--help"},
		{"-h"},
		{"repo", "--help"},
		{"--help", "repo"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			_, err := parsearDeploy(args)
			if !errors.Is(err, flag.ErrHelp) {
				t.Fatalf("parsearDeploy(%q) dio %v, se esperaba flag.ErrHelp", args, err)
			}
		})
	}
}

func TestEjecutarCodigosDeSalida(t *testing.T) {
	casos := []struct {
		nombre   string
		args     []string
		codigo   int
		enStdout string
		enStderr string
	}{
		{"deploy --help", []string{"deploy", "--help"}, 0, usoDeploy, ""},
		{"deploy -h", []string{"deploy", "-h"}, 0, usoDeploy, ""},
		{"sin argumentos", nil, 1, "", usoDeploy},
		{"comando desconocido", []string{"jugar"}, 1, "", "comando desconocido"},
		{"deploy sin repo", []string{"deploy"}, 1, "", "falta el repo"},
		{"deploy con repo con guion", []string{"deploy", "--", "-u"}, 1, "", "empieza por '-'"},
	}

	for _, c := range casos {
		t.Run(c.nombre, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			codigo := ejecutar(c.args, &stdout, &stderr)

			if codigo != c.codigo {
				t.Errorf("codigo = %d, se esperaba %d (stdout=%q stderr=%q)",
					codigo, c.codigo, stdout.String(), stderr.String())
			}
			if c.enStdout != "" && !strings.Contains(stdout.String(), c.enStdout) {
				t.Errorf("stdout = %q, deberia contener %q", stdout.String(), c.enStdout)
			}
			if c.enStdout == "" && stdout.Len() != 0 {
				t.Errorf("stdout = %q, se esperaba vacio", stdout.String())
			}
			if c.enStderr != "" && !strings.Contains(stderr.String(), c.enStderr) {
				t.Errorf("stderr = %q, deberia contener %q", stderr.String(), c.enStderr)
			}
		})
	}
}

// El uso tiene que nombrar el comando y la bandera.
func TestUsoDeploy(t *testing.T) {
	for _, trozo := range []string{"mh deploy", "--port", "<repo>"} {
		if !strings.Contains(usoDeploy, trozo) {
			t.Errorf("usoDeploy = %q, deberia contener %q", usoDeploy, trozo)
		}
	}
}

// --- (6) la secuencia real de dockerCrearYArrancar ----------------------

// dockerFalso sustituye a dockerSalida y apunta cada invocacion, para poder
// probar sin Docker la secuencia create -> start -> rm.
type dockerFalso struct {
	llamadas  [][]string
	idCreado  string
	errCreate error
	errStart  error
	errRemove error
	// salidaInspect y errInspect contestan al `docker image inspect` con el
	// que leerPuertosExpuestos lee el EXPOSE de la imagen.
	salidaInspect string
	errInspect    error
	// fallosStart hace que los primeros N `start` fallen con errStart y los
	// siguientes salgan bien, para ejercitar los reintentos. Si se deja en 0,
	// errStart hace fallar todos los `start`.
	fallosStart int

	conCuenta bool // interno: si fallosStart venia puesto
}

func (d *dockerFalso) instalar(t *testing.T) {
	t.Helper()
	d.conCuenta = d.fallosStart > 0
	anterior := dockerSalida
	dockerSalida = d.correr
	t.Cleanup(func() { dockerSalida = anterior })
}

func (d *dockerFalso) correr(args ...string) (string, error) {
	d.llamadas = append(d.llamadas, args)

	switch args[0] {
	case "image":
		// docker image inspect --format {{json .Config.ExposedPorts}}
		if d.errInspect != nil {
			return "", d.errInspect
		}
		return d.salidaInspect, nil

	case "create":
		if d.errCreate != nil {
			return "", d.errCreate
		}
		return d.idCreado, nil

	case "start":
		if d.fallosStart > 0 {
			d.fallosStart--
			return "", d.errStart
		}
		if d.errStart != nil && !d.conCuenta {
			return "", d.errStart
		}
		return args[1], nil

	case "rm":
		if d.errRemove != nil {
			return "", d.errRemove
		}
		return args[len(args)-1], nil
	}

	return "", fmt.Errorf("el test no esperaba docker %q", args)
}

func (d *dockerFalso) verbos() []string {
	var v []string
	for _, l := range d.llamadas {
		v = append(v, l[0])
	}
	return v
}

func TestDockerCrearYArrancarCaminoBueno(t *testing.T) {
	d := &dockerFalso{idCreado: "4f1b2c3d4e5f6a7b8c9d"}
	d.instalar(t)

	id, err := dockerCrearYArrancar("mh/app:abc", 49213, puertoExpuesto{numero: 8080, protocolo: "tcp"})
	if err != nil {
		t.Fatalf("error inesperado: %v", err)
	}
	if id != d.idCreado {
		t.Errorf("id = %q, se esperaba %q", id, d.idCreado)
	}

	if got := strings.Join(d.verbos(), ","); got != "create,start" {
		t.Errorf("secuencia = %s, se esperaba create,start", got)
	}

	// El create publica solo en loopback y con el protocolo correcto.
	create := strings.Join(d.llamadas[0], " ")
	if !strings.Contains(create, "127.0.0.1:49213:8080/tcp") {
		t.Errorf("create = %q, falta la publicacion en loopback", create)
	}
	if strings.Contains(create, "0.0.0.0") {
		t.Errorf("create = %q, nunca se publica en 0.0.0.0", create)
	}
	if d.llamadas[1][1] != d.idCreado {
		t.Errorf("start = %q, deberia arrancar el id que dio create", d.llamadas[1])
	}
}

func TestDockerCrearYArrancarUdpPublicaUdp(t *testing.T) {
	d := &dockerFalso{idCreado: "abc123456789"}
	d.instalar(t)

	if _, err := dockerCrearYArrancar("mh/dns:abc", 51700, puertoExpuesto{numero: 53, protocolo: "udp"}); err != nil {
		t.Fatalf("error inesperado: %v", err)
	}
	if create := strings.Join(d.llamadas[0], " "); !strings.Contains(create, "127.0.0.1:51700:53/udp") {
		t.Errorf("create = %q, deberia publicar 53/udp", create)
	}
}

// Si start falla y el borrado sale bien, el error se queda reintentable y se
// ha limpiado el contenedor.
func TestDockerCrearYArrancarBorraTrasFalloDeStart(t *testing.T) {
	d := &dockerFalso{
		idCreado: "4f1b2c3d4e5f6a7b8c9d",
		errStart: errors.New("Bind for 127.0.0.1:49213 failed: port is already allocated"),
	}
	d.instalar(t)

	_, err := dockerCrearYArrancar("mh/app:abc", 49213, puertoExpuesto{numero: 8080, protocolo: "tcp"})
	if err == nil {
		t.Fatal("se esperaba un error")
	}

	if got := strings.Join(d.verbos(), ","); got != "create,start,rm" {
		t.Fatalf("secuencia = %s, se esperaba create,start,rm", got)
	}
	rm := d.llamadas[2]
	if rm[len(rm)-1] != d.idCreado {
		t.Errorf("rm = %q, deberia borrar el contenedor creado", rm)
	}

	// El puerto estaba cogido: este sigue siendo reintentable.
	if !esPuertoOcupado(err) {
		t.Errorf("error = %q, deberia ser reintentable si la limpieza salio bien", err)
	}
	var noReintentable errorNoReintentable
	if errors.As(err, &noReintentable) {
		t.Errorf("error = %q, no deberia estar marcado como no reintentable", err)
	}
}

// Si ademas falla el borrado, el error se marca no reintentable para no ir
// dejando contenedores creados en cada vuelta.
func TestDockerCrearYArrancarNoReintentableSiFallaElBorrado(t *testing.T) {
	d := &dockerFalso{
		idCreado:  "4f1b2c3d4e5f6a7b8c9d",
		errStart:  errors.New("Bind for 127.0.0.1:49213 failed: port is already allocated"),
		errRemove: errors.New("docker rm: No such container"),
	}
	d.instalar(t)

	_, err := dockerCrearYArrancar("mh/app:abc", 49213, puertoExpuesto{numero: 8080, protocolo: "tcp"})
	if err == nil {
		t.Fatal("se esperaba un error")
	}

	var noReintentable errorNoReintentable
	if !errors.As(err, &noReintentable) {
		t.Fatalf("error = %q, deberia ser errorNoReintentable", err)
	}
	if esPuertoOcupado(err) {
		t.Errorf("error = %q, no deberia reintentarse aunque hable de puerto ocupado", err)
	}
	// El mensaje conserva las dos causas.
	if !strings.Contains(err.Error(), "port is already allocated") {
		t.Errorf("error = %q, deberia conservar el fallo de start", err)
	}
	if !strings.Contains(err.Error(), "No such container") {
		t.Errorf("error = %q, deberia conservar el fallo de borrado", err)
	}
}

func TestDockerCrearYArrancarCreateFalla(t *testing.T) {
	d := &dockerFalso{errCreate: errors.New("no such image: mh/app:abc")}
	d.instalar(t)

	if _, err := dockerCrearYArrancar("mh/app:abc", 49213, puertoExpuesto{numero: 8080, protocolo: "tcp"}); err == nil {
		t.Fatal("se esperaba un error")
	}
	if got := strings.Join(d.verbos(), ","); got != "create" {
		t.Errorf("secuencia = %s, si create falla no se arranca ni se borra", got)
	}
}

func TestDockerCrearYArrancarCreateSinId(t *testing.T) {
	d := &dockerFalso{idCreado: ""}
	d.instalar(t)

	if _, err := dockerCrearYArrancar("mh/app:abc", 49213, puertoExpuesto{numero: 8080, protocolo: "tcp"}); err == nil {
		t.Fatal("se esperaba un error cuando create no devuelve id")
	}
	if got := strings.Join(d.verbos(), ","); got != "create" {
		t.Errorf("secuencia = %s, sin id no se puede arrancar", got)
	}
}

// La secuencia completa de verdad: arrancarConReintentos sobre el
// dockerCrearYArrancar real, con los dos primeros start fallando por puerto
// cogido. Cada intento fallido tiene que haber borrado su contenedor.
func TestArrancarConReintentosSobreLaSecuenciaReal(t *testing.T) {
	d := &dockerFalso{
		idCreado:    "4f1b2c3d4e5f6a7b8c9d",
		errStart:    errors.New("Bind for 127.0.0.1:0 failed: port is already allocated"),
		fallosStart: 2,
	}
	d.instalar(t)

	puertos := []int{40000, 40001, 40002}
	i := 0

	id, puerto, err := arrancarConReintentos(5,
		func() (int, error) {
			p := puertos[i]
			i++
			return p, nil
		},
		func(puertoHost int) (string, error) {
			return dockerCrearYArrancar("mh/app:abc", puertoHost, puertoExpuesto{numero: 8080, protocolo: "tcp"})
		},
	)
	if err != nil {
		t.Fatalf("error inesperado: %v", err)
	}
	if id != d.idCreado {
		t.Errorf("id = %q, se esperaba %q", id, d.idCreado)
	}
	if puerto != 40002 {
		t.Errorf("puerto = %d, se esperaba 40002 (el tercer intento)", puerto)
	}

	// create,start,rm (x2 fallidos) + create,start (el bueno).
	if got := strings.Join(d.verbos(), ","); got != "create,start,rm,create,start,rm,create,start" {
		t.Errorf("secuencia = %s", got)
	}

	// Los dos intentos fallidos se limpiaron: tantos rm como starts fallidos.
	rms := 0
	for _, v := range d.verbos() {
		if v == "rm" {
			rms++
		}
	}
	if rms != 2 {
		t.Errorf("rm = %d, se esperaban 2: un borrado por intento fallido", rms)
	}
}

// --- MH-14: cliente de la API admin de Caddy -----------------------------

// caddyFalso imita la API admin de Caddy sobre un arbol de config de verdad,
// no solo un array de rutas: hace falta el arbol entero porque el GET de
// /config/ es lo que mira mh para asegurar la forma antes de insertar.
//
// Las semanticas que modela son las de Caddy: un POST sobre un array ANADE AL
// FINAL y un PUT sobre un indice INSERTA en esa posicion (con la cota
// idx > len, asi que el indice 0 entra en un array vacio); un PUT sobre una
// clave la CREA y da 409 si la clave ya esta, valga lo que valga, null
// incluido; un PATCH REEMPLAZA y exige que la clave exista. Modelarlas, y no
// solo contestar 200, es lo que deja ver en los tests el orden resultante y, con
// el, si se hubiera elegido el verbo equivocado.
type caddyFalso struct {
	// config es el arbol que tiene este Caddy, el mismo que contesta el GET.
	// Nil es un Caddy sin config cargada, que contesta null.
	config     map[string]any
	peticiones []peticionFalsa
	// estado y cuerpo, si estado no es 0, hacen que se contesten tal cual,
	// para probar los errores con cuerpo.
	estado int
	cuerpo string
	// vistasGet es lo que contestan los GET por orden, y cuando se agota se
	// contesta config. Sirve para montar la carrera: el primer GET ve una cosa
	// y el siguiente, despues del 409, ve la de verdad.
	vistasGet []map[string]any
	// falloEn hace que una peticion concreta, clavada por "METODO path",
	// conteste con ese estado y cuerpo. Asi se prueba el error de cada paso
	// por separado y no solo el de la primera peticion que salga.
	falloEn map[string]falloFalso
}

type falloFalso struct {
	estado int
	cuerpo string
}

type peticionFalsa struct {
	metodo string
	ruta   string
	tipo   string
	cuerpo string
}

const (
	servidorDeSrv0 = "/config/apps/http/servers/" + servidorCaddyPorDefecto
	rutasDeSrv0    = servidorDeSrv0 + "/routes"
)

func (c *caddyFalso) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	crudo, _ := io.ReadAll(r.Body)
	c.peticiones = append(c.peticiones, peticionFalsa{
		metodo: r.Method,
		ruta:   r.URL.Path,
		tipo:   r.Header.Get("Content-Type"),
		cuerpo: string(crudo),
	})

	if c.estado != 0 {
		w.WriteHeader(c.estado)
		_, _ = io.WriteString(w, c.cuerpo)
		return
	}

	if fallo, hay := c.falloEn[r.Method+" "+r.URL.Path]; hay {
		w.WriteHeader(fallo.estado)
		_, _ = io.WriteString(w, fallo.cuerpo)
		return
	}

	if r.Method == http.MethodGet {
		if r.URL.Path != "/config/" {
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"error":"unknown config path"}`)
			return
		}
		vista := c.config
		if len(c.vistasGet) > 0 {
			vista, c.vistasGet = c.vistasGet[0], c.vistasGet[1:]
		}
		w.Header().Set("Content-Type", "application/json")
		// Sin config cargada, Caddy contesta null.
		if vista == nil {
			_, _ = io.WriteString(w, "null")
			return
		}
		_ = json.NewEncoder(w).Encode(vista)
		return
	}

	if !strings.HasPrefix(r.URL.Path, "/config/") {
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"error":"unknown config path"}`)
		return
	}

	var valor any
	if err := json.Unmarshal(crudo, &valor); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprintf(w, `{"error":%q}`, "json decode: "+err.Error())
		return
	}

	partes := strings.Split(strings.Trim(strings.TrimPrefix(r.URL.Path, "/config/"), "/"), "/")
	if codigo, motivo := c.aplicar(r.Method, partes, valor); motivo != "" {
		w.WriteHeader(codigo)
		fmt.Fprintf(w, `{"error":%q}`, motivo)
		return
	}
	w.WriteHeader(http.StatusOK)
}

// aplicar escribe en el arbol y devuelve el codigo y el motivo con los que
// contestaria Caddy, o "" si fue bien. La ultima parte del path decide la
// semantica: un numero es un indice de array, cualquier otra cosa es una clave.
func (c *caddyFalso) aplicar(metodo string, partes []string, valor any) (int, string) {
	if len(partes) == 0 || partes[0] == "" {
		return http.StatusBadRequest, "empty config path"
	}

	ultima := partes[len(partes)-1]
	if idx, err := strconv.Atoi(ultima); err == nil {
		return c.aplicarEnIndice(metodo, partes[:len(partes)-1], idx, valor)
	}
	return c.aplicarEnClave(metodo, partes[:len(partes)-1], ultima, valor)
}

// errorDeRouteList es, palabra por palabra, lo que contesta Caddy 2.10.0 a un
// PUT sobre .../routes/0 cuando la clave routes no esta: un 500 que no dice en
// ningun momento que lo que falta es un array. Por dentro llega a construir
// "routes": {"0": ...}, pero la carga falla y la config anterior se restaura,
// asi que no queda nada malformado escrito. Es el 500 criptico, y no una config
// corrupta, lo que evita la guarda de mh.
const errorDeRouteList = "loading new config: loading http app module: decoding module config: " +
	"http: json: cannot unmarshal object into Go struct field Server.servers.routes " +
	"of type caddyhttp.RouteList"

func (c *caddyFalso) aplicarEnIndice(metodo string, rutaDelArray []string, idx int, valor any) (int, string) {
	if len(rutaDelArray) == 0 {
		return http.StatusBadRequest, "cannot index the config root"
	}
	padre, motivo := c.bajar(rutaDelArray[:len(rutaDelArray)-1])
	if motivo != "" {
		return http.StatusBadRequest, motivo
	}
	nombre := rutaDelArray[len(rutaDelArray)-1]

	actual, hay := padre[nombre]
	if !hay || actual == nil {
		// La config NO se toca: Caddy restaura la anterior al fallar la carga.
		return http.StatusInternalServerError, errorDeRouteList
	}

	arr, ok := actual.([]any)
	if !ok {
		return http.StatusInternalServerError, errorDeRouteList
	}
	// La cota de Caddy es idx > len, con el > estricto: en un array vacio solo
	// pasa el indice 0.
	if idx < 0 || idx > len(arr) {
		return http.StatusBadRequest, fmt.Sprintf("array index out of bounds: %d", idx)
	}

	if metodo != http.MethodPut {
		return http.StatusMethodNotAllowed, "method not allowed on an array index: " + metodo
	}
	arr = append(arr, nil)
	copy(arr[idx+1:], arr[idx:])
	arr[idx] = valor
	padre[nombre] = arr
	return 0, ""
}

func (c *caddyFalso) aplicarEnClave(metodo string, rutaPadre []string, clave string, valor any) (int, string) {
	padre, motivo := c.bajar(rutaPadre)
	if motivo != "" {
		return http.StatusBadRequest, motivo
	}
	actual, hay := padre[clave]

	// POST sobre un array anade al final: es la semantica de Caddy, y es la
	// que deja escrito en un test por que el verbo de mh no es POST.
	if arr, esArray := actual.([]any); esArray && metodo == http.MethodPost {
		padre[clave] = append(arr, valor)
		return 0, ""
	}

	switch metodo {
	case http.MethodPut:
		// 409 en cuanto la clave EXISTE, aunque valga null: el Caddy real mira
		// si la clave esta, no lo que vale. Modelarlo con "hay && actual !=
		// nil" dejaba pasar el caso de "routes": null con un 200 que el Caddy
		// de verdad no da, y el test se quedaba verde con el bug dentro.
		if hay {
			// Medido: 409 con este texto, no un 400.
			return http.StatusConflict, fmt.Sprintf(
				"[/config/%s] key already exists: %s",
				strings.Join(append(rutaPadre, clave), "/"), clave)
		}
		padre[clave] = valor
		return 0, ""
	case http.MethodPatch:
		// PATCH reemplaza un valor que ya esta, asi que exige que la clave
		// exista; un null cuenta como que existe.
		if !hay {
			return http.StatusBadRequest, fmt.Sprintf("unknown object: %s", clave)
		}
		padre[clave] = valor
		return 0, ""
	case http.MethodPost:
		padre[clave] = valor
		return 0, ""
	default:
		return http.StatusMethodNotAllowed, "method not allowed: " + metodo
	}
}

// bajar llega al mapa que cuelga de una cadena de claves, creando los niveles
// que falten. Crearlos como mapas es correcto: apps, http y servers son
// objetos en la config de Caddy. El unico que tiene que ser array es routes, y
// por eso un indice nunca pasa por aqui.
func (c *caddyFalso) bajar(claves []string) (map[string]any, string) {
	if c.config == nil {
		c.config = map[string]any{}
	}
	m := c.config
	for _, clave := range claves {
		actual, hay := m[clave]
		if !hay || actual == nil {
			nuevo := map[string]any{}
			m[clave] = nuevo
			m = nuevo
			continue
		}
		mapa, ok := actual.(map[string]any)
		if !ok {
			return nil, clave + " is not an object"
		}
		m = mapa
	}
	return m, ""
}

// rutasDeLaConfig saca el array de rutas tal y como quedo. Falla el test si
// routes no quedo siendo un array.
func (c *caddyFalso) rutasDeLaConfig(t *testing.T) []rutaCaddy {
	t.Helper()
	servidores, ok := mapaEn(c.config, "apps", "http", "servers")
	if !ok {
		t.Fatalf("la config no tiene apps/http/servers: %v", c.config)
	}
	srv, ok := servidores[servidorCaddyPorDefecto].(map[string]any)
	if !ok {
		t.Fatalf("la config no tiene el servidor %s: %v", servidorCaddyPorDefecto, servidores)
	}
	arr, ok := srv["routes"].([]any)
	if !ok {
		t.Fatalf("routes quedo como %s y no como un array: %v", tipoJSON(srv["routes"]), srv["routes"])
	}

	crudo, err := json.Marshal(arr)
	if err != nil {
		t.Fatalf("Marshal de las rutas dio error: %v", err)
	}
	var rutas []rutaCaddy
	if err := json.Unmarshal(crudo, &rutas); err != nil {
		t.Fatalf("Unmarshal de las rutas dio error: %v", err)
	}
	return rutas
}

func (c *caddyFalso) ids(t *testing.T) []string {
	t.Helper()
	var ids []string
	for _, r := range c.rutasDeLaConfig(t) {
		ids = append(ids, r.ID)
	}
	return ids
}

// secuencia es el "METODO path" de cada peticion que llego, en orden, para
// poder afirmar la secuencia entera y no solo la ultima llamada.
func (c *caddyFalso) secuencia() []string {
	var s []string
	for _, p := range c.peticiones {
		s = append(s, p.metodo+" "+p.ruta)
	}
	return s
}

// comoMapa pasa una ruta por JSON para meterla en el arbol del falso igual que
// la tendria Caddy.
func comoMapa(t *testing.T, ruta rutaCaddy) map[string]any {
	t.Helper()
	crudo, err := json.Marshal(ruta)
	if err != nil {
		t.Fatalf("Marshal dio error: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(crudo, &m); err != nil {
		t.Fatalf("Unmarshal dio error: %v", err)
	}
	return m
}

// --- los tres estados del dia uno ---------------------------------------

// configConRutas es un Caddy ya configurado: srv0 con su array de rutas, vacio
// si no se le pasa ninguna.
func configConRutas(t *testing.T, rutas ...rutaCaddy) map[string]any {
	t.Helper()
	arr := []any{}
	for _, r := range rutas {
		arr = append(arr, comoMapa(t, r))
	}
	return map[string]any{"apps": map[string]any{"http": map[string]any{
		"servers": map[string]any{servidorCaddyPorDefecto: map[string]any{
			"listen": []any{":443"},
			"routes": arr,
		}},
	}}}
}

// configSinRutas es srv0 existiendo pero sin la clave routes: el caso en el que
// el PUT sobre routes/0 se cae con el 500 de RouteList.
func configSinRutas() map[string]any {
	return map[string]any{"apps": map[string]any{"http": map[string]any{
		"servers": map[string]any{servidorCaddyPorDefecto: map[string]any{
			"listen": []any{":443"},
		}},
	}}}
}

// configRoutesNull es srv0 con la clave routes puesta y valiendo null: la clave
// existe, asi que crearla da 409, y el array sigue sin estar.
func configRoutesNull() map[string]any {
	return map[string]any{"apps": map[string]any{"http": map[string]any{
		"servers": map[string]any{servidorCaddyPorDefecto: map[string]any{
			"listen": []any{"127.0.0.1:18443"},
			"routes": nil,
		}},
	}}}
}

// configServidorRaro es srv0 existiendo y sin ser un objeto.
func configServidorRaro() map[string]any {
	return map[string]any{"apps": map[string]any{"http": map[string]any{
		"servers": map[string]any{servidorCaddyPorDefecto: "ni idea"},
	}}}
}

// configSinServidor es un Caddy con la app http levantada y sin srv0.
func configSinServidor() map[string]any {
	return map[string]any{"apps": map[string]any{"http": map[string]any{
		"servers": map[string]any{},
	}}}
}

// caddyDePrueba levanta el Caddy falso con la config que se le pase y devuelve
// un cliente apuntado a el. La direccion sale del propio httptest.Server: el
// cliente no sabe que no esta hablando con Caddy.
func caddyDePrueba(t *testing.T, config map[string]any) (*caddyFalso, clienteCaddy) {
	t.Helper()
	falso := &caddyFalso{config: config}
	srv := httptest.NewServer(falso)
	t.Cleanup(srv.Close)
	return falso, nuevoClienteCaddy(strings.TrimPrefix(srv.URL, "http://"), servidorCaddyPorDefecto)
}

// rutaRespaldoDePrueba imita el respaldo 404 de MH-16, que no entra en este PR:
// coincide con cualquier host y vive al final del array. Es lo que hace que el
// orden importe, asi que el test la pone para comprobar que la ruta de la app
// queda DELANTE de ella.
func rutaRespaldoDePrueba() rutaCaddy {
	return rutaCaddy{
		ID:     "mh-respaldo-404",
		Handle: []manejadorCaddy{{Handler: "static_response"}},
	}
}

func TestPublicarRutaUsaPutSobreElIndiceCero(t *testing.T) {
	falso, caddy := caddyDePrueba(t, configConRutas(t))

	if err := caddy.publicarRutaAntesDelRespaldo(rutaDeApp("app", "app.juanrz24.dev", "127.0.0.1:49213")); err != nil {
		t.Fatalf("publicarRutaAntesDelRespaldo dio error: %v", err)
	}

	// Sobre un Caddy ya configurado son dos: el GET que asegura la forma y el
	// PUT que inserta.
	if quiero := []string{"GET /config/", "PUT " + rutasDeSrv0 + "/0"}; !iguales(falso.secuencia(), quiero) {
		t.Fatalf("secuencia = %v, se esperaba %v", falso.secuencia(), quiero)
	}
	p := falso.peticiones[len(falso.peticiones)-1]

	// PUT sobre un indice inserta; POST sobre el array anade al final, detras
	// del respaldo, y entonces todo contesta 404.
	if p.metodo != http.MethodPut {
		t.Errorf("metodo = %s, se esperaba PUT (POST anadiria al final, detras del respaldo)", p.metodo)
	}
	if quiero := rutasDeSrv0 + "/0"; p.ruta != quiero {
		t.Errorf("ruta = %s, se esperaba %s", p.ruta, quiero)
	}
	if !strings.Contains(p.tipo, "application/json") {
		t.Errorf("Content-Type = %q, se esperaba application/json", p.tipo)
	}
}

// El test del tropiezo: con PUT la ruta de la app queda delante del respaldo;
// con POST quedaria detras y el respaldo se tragaria el trafico.
func TestPublicarRutaQuedaDelanteDelRespaldo(t *testing.T) {
	t.Run("put inserta delante", func(t *testing.T) {
		falso, caddy := caddyDePrueba(t, configConRutas(t, rutaRespaldoDePrueba()))

		if err := caddy.publicarRutaAntesDelRespaldo(
			rutaDeApp("tareas", "tareas.juanrz24.dev", "127.0.0.1:49213")); err != nil {
			t.Fatalf("publicarRutaAntesDelRespaldo dio error: %v", err)
		}

		ids := falso.ids(t)
		quiero := []string{"mh-tareas", "mh-respaldo-404"}
		if len(ids) != len(quiero) || ids[0] != quiero[0] || ids[1] != quiero[1] {
			t.Fatalf("orden = %v, se esperaba %v: la ruta de la app tiene que ir ANTES del respaldo", ids, quiero)
		}
	})

	t.Run("post dejaria la app detras del respaldo", func(t *testing.T) {
		// No se llama al cliente: se hace el POST a mano sobre el mismo falso
		// para dejar escrito en un test por que el verbo no es POST.
		falso, caddy := caddyDePrueba(t, configConRutas(t, rutaRespaldoDePrueba()))

		cuerpo, err := json.Marshal(rutaDeApp("tareas", "tareas.juanrz24.dev", "127.0.0.1:49213"))
		if err != nil {
			t.Fatalf("Marshal dio error: %v", err)
		}
		resp, err := http.Post(caddy.base()+rutasDeSrv0, "application/json", bytes.NewReader(cuerpo))
		if err != nil {
			t.Fatalf("POST dio error: %v", err)
		}
		defer resp.Body.Close()

		ids := falso.ids(t)
		if len(ids) != 2 || ids[0] != "mh-respaldo-404" {
			t.Fatalf("orden = %v, con POST se esperaba el respaldo delante", ids)
		}
	})
}

func TestPublicarRutaPropagaElMotivoDelCuerpoJSON(t *testing.T) {
	falso, caddy := caddyDePrueba(t, configConRutas(t))
	// El fallo va clavado en el PUT que inserta la ruta, para que lo que se
	// pruebe sea el error de ese paso y no el de la lectura de la config.
	falso.falloEn = map[string]falloFalso{
		"PUT " + rutasDeSrv0 + "/0": {
			estado: http.StatusBadRequest,
			cuerpo: `{"error":"loading new config: http.handlers.reverse_proxy: invalid dial address"}`,
		},
	}

	err := caddy.publicarRutaAntesDelRespaldo(rutaDeApp("app", "app.juanrz24.dev", "x"))
	if err == nil {
		t.Fatal("una respuesta 400 deberia dar error")
	}
	// El motivo dice mucho mas que el codigo, asi que tiene que salir.
	for _, trozo := range []string{"invalid dial address", "400"} {
		if !strings.Contains(err.Error(), trozo) {
			t.Errorf("error = %q, deberia contener %q", err, trozo)
		}
	}
}

func TestPublicarRutaConCuerpoQueNoEsElJSONEsperado(t *testing.T) {
	casos := []struct {
		nombre    string
		estado    int
		cuerpo    string
		contiene  string
		noContien string
	}{
		{
			nombre:   "html",
			estado:   http.StatusBadGateway,
			cuerpo:   "<html><body>502 Bad Gateway</body></html>",
			contiene: "502 Bad Gateway",
		},
		{
			nombre:   "texto plano multilinea",
			estado:   http.StatusInternalServerError,
			cuerpo:   "algo\nse\trompio\n",
			contiene: "algo se rompio",
		},
		{
			nombre:   "json pero sin campo error",
			estado:   http.StatusBadRequest,
			cuerpo:   `{"motivo":"otra forma"}`,
			contiene: "otra forma",
		},
		{
			nombre:   "json con error vacio",
			estado:   http.StatusBadRequest,
			cuerpo:   `{"error":"   "}`,
			contiene: "400",
		},
		{
			nombre:   "cuerpo vacio",
			estado:   http.StatusConflict,
			cuerpo:   "",
			contiene: "sin dar motivo",
		},
	}

	for _, c := range casos {
		t.Run(c.nombre, func(t *testing.T) {
			falso, caddy := caddyDePrueba(t, configConRutas(t))
			falso.estado = c.estado
			falso.cuerpo = c.cuerpo

			// Lo que no puede pasar es caerse por un cuerpo inesperado.
			err := caddy.publicarRutaAntesDelRespaldo(rutaDeApp("app", "app.juanrz24.dev", "127.0.0.1:1"))
			if err == nil {
				t.Fatalf("estado %d deberia dar error", c.estado)
			}
			if !strings.Contains(err.Error(), c.contiene) {
				t.Errorf("error = %q, deberia contener %q", err, c.contiene)
			}
		})
	}
}

// Un cuerpo enorme no se mete entero en el mensaje de error.
func TestPublicarRutaAcotaElCuerpoDelError(t *testing.T) {
	falso, caddy := caddyDePrueba(t, configConRutas(t))
	falso.estado = http.StatusInternalServerError
	falso.cuerpo = strings.Repeat("x", 50_000)

	err := caddy.publicarRutaAntesDelRespaldo(rutaDeApp("app", "app.juanrz24.dev", "127.0.0.1:1"))
	if err == nil {
		t.Fatal("un 500 deberia dar error")
	}
	if len(err.Error()) > maxCuerpoError+300 {
		t.Errorf("el mensaje mide %d bytes: el cuerpo tendria que venir acotado", len(err.Error()))
	}
	if !strings.Contains(err.Error(), "cortado") {
		t.Errorf("error = %q, deberia marcar que el cuerpo se corto", err)
	}
}

// Un cuerpo con bytes que no son UTF-8 valido tampoco puede tirar nada abajo.
func TestEnUnaLineaNoRompeRunesAlCortar(t *testing.T) {
	// Un rune de 3 bytes para que el corte en maxCuerpoError (512) caiga en
	// medio de uno y haya que retroceder.
	largo := enUnaLinea(strings.Repeat("€", maxCuerpoError))
	if !strings.HasSuffix(largo, "... (cortado)") {
		t.Fatalf("enUnaLinea no corto: %q", largo)
	}
	if !utf8.ValidString(largo) {
		t.Error("enUnaLinea dejo un rune a medias")
	}
}

// transporteRoto hace fallar cualquier peticion, para probar que el fallo de
// red se propaga nombrando la direccion de la API.
type transporteRoto struct{}

func (transporteRoto) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("en esta maquina no hay Caddy")
}

// clienteHTTP es variable de paquete justo para esto: sustituirla y no
// necesitar Caddy.
func TestClienteHTTPEsSustituible(t *testing.T) {
	anterior := clienteHTTP
	clienteHTTP = &http.Client{Transport: transporteRoto{}}
	t.Cleanup(func() { clienteHTTP = anterior })

	caddy := nuevoClienteCaddy("caddy.interno:2019", servidorCaddyPorDefecto)
	err := caddy.publicarRutaAntesDelRespaldo(rutaDeApp("app", "app.juanrz24.dev", "127.0.0.1:1"))
	if err == nil {
		t.Fatal("sin red deberia dar error")
	}
	for _, trozo := range []string{"caddy.interno:2019", "no hay Caddy"} {
		if !strings.Contains(err.Error(), trozo) {
			t.Errorf("error = %q, deberia contener %q", err, trozo)
		}
	}
}

func TestBaseDelClienteCaddy(t *testing.T) {
	casos := []struct{ admin, base string }{
		{"localhost:2019", "http://localhost:2019"},
		{"http://localhost:2019", "http://localhost:2019"},
		{"http://localhost:2019/", "http://localhost:2019"},
		{"https://caddy.interno:2019", "https://caddy.interno:2019"},
		{"", "http://" + adminCaddyPorDefecto},
		{"   ", "http://" + adminCaddyPorDefecto},
	}

	for _, c := range casos {
		t.Run(c.admin, func(t *testing.T) {
			if b := nuevoClienteCaddy(c.admin, servidorCaddyPorDefecto).base(); b != c.base {
				t.Errorf("base() = %q, se esperaba %q", b, c.base)
			}
		})
	}
}

// --- MH-14: la direccion de la API, por bandera o por entorno ------------

// limpiarEntornoMH deja las tres variables sin poner, para que el entorno de
// quien corra los tests no cambie el resultado.
func limpiarEntornoMH(t *testing.T) {
	t.Helper()
	for _, v := range []string{envAdminCaddy, envDominioBase, envHostsReservados} {
		t.Setenv(v, "")
	}
}

func TestAjustesDeBanderaOEntorno(t *testing.T) {
	casos := []struct {
		nombre      string
		entorno     map[string]string
		args        []string
		admin       string
		dominio     string
		reservados  []string
		compararRes bool
	}{
		{
			nombre:      "por defecto",
			args:        []string{"app"},
			admin:       "localhost:2019",
			dominio:     "juanrz24.dev",
			reservados:  hostsReservadosPorDefecto,
			compararRes: true,
		},
		{
			nombre:  "de la bandera",
			args:    []string{"--caddy-admin", "homelab:2019", "--base-domain", "ejemplo.test", "app"},
			admin:   "homelab:2019",
			dominio: "ejemplo.test",
		},
		{
			nombre:  "de la variable de entorno",
			entorno: map[string]string{envAdminCaddy: "entorno:2019", envDominioBase: "entorno.test"},
			args:    []string{"app"},
			admin:   "entorno:2019",
			dominio: "entorno.test",
		},
		{
			nombre:  "la bandera gana a la variable",
			entorno: map[string]string{envAdminCaddy: "entorno:2019", envDominioBase: "entorno.test"},
			args:    []string{"--caddy-admin", "bandera:2019", "--base-domain", "bandera.test", "app"},
			admin:   "bandera:2019",
			dominio: "bandera.test",
		},
		{
			nombre:  "variable vacia es como no puesta",
			entorno: map[string]string{envAdminCaddy: "  "},
			args:    []string{"app"},
			admin:   "localhost:2019",
			dominio: "juanrz24.dev",
		},
		{
			nombre:      "reservados de la bandera",
			args:        []string{"--reserved-hosts", "uno.test, dos.test ,,", "app"},
			admin:       "localhost:2019",
			dominio:     "juanrz24.dev",
			reservados:  []string{"uno.test", "dos.test"},
			compararRes: true,
		},
		{
			nombre:      "reservados de la variable",
			entorno:     map[string]string{envHostsReservados: "SOLO.TEST"},
			args:        []string{"app"},
			admin:       "localhost:2019",
			dominio:     "juanrz24.dev",
			reservados:  []string{"solo.test"},
			compararRes: true,
		},
		{
			nombre:      "reservados vaciados a proposito",
			args:        []string{"--reserved-hosts", "", "app"},
			admin:       "localhost:2019",
			dominio:     "juanrz24.dev",
			reservados:  nil,
			compararRes: true,
		},
		{
			nombre:      "la bandera de reservados gana a la variable",
			entorno:     map[string]string{envHostsReservados: "entorno.test"},
			args:        []string{"--reserved-hosts", "bandera.test", "app"},
			admin:       "localhost:2019",
			dominio:     "juanrz24.dev",
			reservados:  []string{"bandera.test"},
			compararRes: true,
		},
	}

	for _, c := range casos {
		t.Run(c.nombre, func(t *testing.T) {
			limpiarEntornoMH(t)
			for k, v := range c.entorno {
				t.Setenv(k, v)
			}

			o, err := parsearDeploy(c.args)
			if err != nil {
				t.Fatalf("parsearDeploy(%q) dio error: %v", c.args, err)
			}
			if o.adminCaddy != c.admin {
				t.Errorf("adminCaddy = %q, se esperaba %q", o.adminCaddy, c.admin)
			}
			if o.dominioBase != c.dominio {
				t.Errorf("dominioBase = %q, se esperaba %q", o.dominioBase, c.dominio)
			}
			if c.compararRes && strings.Join(o.hostsReservados, ",") != strings.Join(c.reservados, ",") {
				t.Errorf("hostsReservados = %v, se esperaba %v", o.hostsReservados, c.reservados)
			}
		})
	}
}

func TestAjustesVaciosEnLaBanderaSeRechazan(t *testing.T) {
	for _, args := range [][]string{
		{"--caddy-admin", "", "app"},
		{"--base-domain", "  ", "app"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			limpiarEntornoMH(t)
			if _, err := parsearDeploy(args); err == nil {
				t.Fatalf("parsearDeploy(%q) no dio error", args)
			}
		})
	}
}

// --- MH-15: host, nombres reservados y @id -------------------------------

func TestHostDeAppEsDeUnSoloNivel(t *testing.T) {
	casos := []struct {
		app, base, host string
	}{
		{"orbit", "juanrz24.dev", "orbit.juanrz24.dev"},
		{"ORBIT", "JuanRZ24.dev", "orbit.juanrz24.dev"},
		{"mi-app", "ejemplo.test", "mi-app.ejemplo.test"},
	}

	for _, c := range casos {
		t.Run(c.host, func(t *testing.T) {
			host := hostDeApp(c.app, c.base)
			if host != c.host {
				t.Errorf("hostDeApp(%q, %q) = %q, se esperaba %q", c.app, c.base, host, c.host)
			}
			// El aplanado es el cambio de diseno: el Universal SSL de
			// Cloudflare no cubre un comodin de segundo nivel.
			if strings.Contains(host, ".apps.") {
				t.Errorf("host = %q: el hostname tiene que ser de un solo nivel, sin apps.", host)
			}
			if n := strings.Count(host, "."); n != strings.Count(c.base, ".")+1 {
				t.Errorf("host = %q: se esperaba una sola etiqueta delante del dominio base", host)
			}
		})
	}
}

func TestHostsReservadosPorDefecto(t *testing.T) {
	// orbit y el sitio de nginx ya estan en uso en el homelab.
	for _, host := range []string{"orbit.juanrz24.dev", "juanrz24.dev"} {
		encontrado := false
		for _, r := range hostsReservadosPorDefecto {
			if r == host {
				encontrado = true
			}
		}
		if !encontrado {
			t.Errorf("hostsReservadosPorDefecto = %v, deberia incluir %q", hostsReservadosPorDefecto, host)
		}
	}
}

func TestComprobarHostReservado(t *testing.T) {
	reservados := []string{"orbit.juanrz24.dev", "juanrz24.dev"}

	if err := comprobarHostReservado("nueva.juanrz24.dev", reservados); err != nil {
		t.Errorf("un host libre no deberia dar error: %v", err)
	}

	err := comprobarHostReservado("orbit.juanrz24.dev", reservados)
	if err == nil {
		t.Fatal("un host reservado deberia dar error")
	}
	// El mensaje tiene que decir el host y que esta reservado.
	for _, trozo := range []string{"orbit.juanrz24.dev", "reservado"} {
		if !strings.Contains(err.Error(), trozo) {
			t.Errorf("error = %q, deberia contener %q", err, trozo)
		}
	}

	// Las mayusculas no son una forma de colarse.
	if err := comprobarHostReservado("ORBIT.juanrz24.dev", reservados); err == nil {
		t.Error("el reservado tendria que comprobarse sin mirar mayusculas")
	}
}

// La colision se comprueba antes de clonar: si llegara al clone, el error
// hablaria de git y no del host reservado.
func TestRechazaHostReservadoAntesDeClonar(t *testing.T) {
	limpiarEntornoMH(t)
	d := &dockerFalso{idCreado: "no-deberia-crearse"}
	d.instalar(t)

	err := ejecutarDeploy([]string{"orbit"})
	if err == nil {
		t.Fatal("un nombre reservado deberia fallar")
	}
	if !strings.Contains(err.Error(), "reservado") {
		t.Fatalf("error = %q: se esperaba el fallo por host reservado, no %q", err, err.Error())
	}
	if strings.Contains(err.Error(), "clonar") {
		t.Errorf("error = %q: se clono antes de comprobar el host reservado", err)
	}
	if len(d.llamadas) != 0 {
		t.Errorf("hubo llamadas a docker: %v", d.verbos())
	}
}

func TestRutaDeAppLlevaElId(t *testing.T) {
	ruta := rutaDeApp("tareas", "tareas.juanrz24.dev", "127.0.0.1:49213")

	// El @id es lo que permitira direccionar la ruta sin saber su posicion:
	// es la pieza de la que depende MH-19.
	if ruta.ID != "mh-tareas" {
		t.Errorf("ID = %q, se esperaba mh-tareas", ruta.ID)
	}

	crudo, err := json.Marshal(ruta)
	if err != nil {
		t.Fatalf("Marshal dio error: %v", err)
	}
	var mapa map[string]json.RawMessage
	if err := json.Unmarshal(crudo, &mapa); err != nil {
		t.Fatalf("Unmarshal dio error: %v", err)
	}
	// La clave tiene que ser exactamente @id, que es como la llama Caddy.
	if _, hay := mapa["@id"]; !hay {
		t.Errorf("la ruta serializada no lleva @id: %s", crudo)
	}
	if string(mapa["@id"]) != `"mh-tareas"` {
		t.Errorf("@id = %s, se esperaba \"mh-tareas\"", mapa["@id"])
	}
}

func TestRutaDeAppApuntaAlHostYAlLoopback(t *testing.T) {
	ruta := rutaDeApp("tareas", "tareas.juanrz24.dev", direccionLoopback(49213))

	if len(ruta.Match) != 1 || len(ruta.Match[0].Host) != 1 ||
		ruta.Match[0].Host[0] != "tareas.juanrz24.dev" {
		t.Fatalf("match = %+v, se esperaba el host tareas.juanrz24.dev", ruta.Match)
	}
	if len(ruta.Handle) != 1 || ruta.Handle[0].Handler != "reverse_proxy" {
		t.Fatalf("handle = %+v, se esperaba un reverse_proxy", ruta.Handle)
	}
	if len(ruta.Handle[0].Upstreams) != 1 || ruta.Handle[0].Upstreams[0].Dial != "127.0.0.1:49213" {
		t.Fatalf("upstreams = %+v, se esperaba 127.0.0.1:49213", ruta.Handle[0].Upstreams)
	}
	// terminal corta la evaluacion, para que el respaldo de MH-16 no se mire
	// ya para este host.
	if !ruta.Terminal {
		t.Error("la ruta deberia ser terminal")
	}
}

func TestComprobarProtocoloRuteable(t *testing.T) {
	if err := comprobarProtocoloRuteable(puertoExpuesto{numero: 8080, protocolo: "tcp"}); err != nil {
		t.Errorf("tcp deberia valer: %v", err)
	}

	err := comprobarProtocoloRuteable(puertoExpuesto{numero: 53, protocolo: "udp"})
	if err == nil {
		t.Fatal("udp no se puede rutear por HTTP: deberia dar error")
	}
	// El mensaje tiene que nombrar la limitacion con nombre propio, para que
	// se lea como un limite del proxy y no como un dato mal escrito.
	for _, trozo := range []string{"53/udp", "HTTP", "tcp"} {
		if !strings.Contains(err.Error(), trozo) {
			t.Errorf("error = %q, deberia contener %q", err, trozo)
		}
	}
	if strings.Contains(strings.ToLower(err.Error()), "protocolo invalido") {
		t.Errorf("error = %q: no es un dato invalido, es una limitacion del proxy", err)
	}
}

func TestComprobarNombreApp(t *testing.T) {
	for _, app := range []string{"app", "mi-app", "app2", "a"} {
		if err := comprobarNombreApp(app); err != nil {
			t.Errorf("comprobarNombreApp(%q) dio error: %v", app, err)
		}
	}
	for _, app := range []string{"", "mi_app", "-app", "app-", "app.otra", strings.Repeat("a", 64)} {
		if err := comprobarNombreApp(app); err == nil {
			t.Errorf("comprobarNombreApp(%q) no dio error", app)
		}
	}
}

// El nombre de la app y la etiqueta de la imagen salen del mismo sitio, para
// que no puedan acabar llamandose distinto.
func TestNombreAppYNombreImagenCoinciden(t *testing.T) {
	casos := []struct{ repo, app string }{
		{"https://github.com/juanrz24/orbit.git", "orbit"},
		{"https://github.com/juanrz24/Orbit", "orbit"},
		{"/ruta/local/mi-app", "mi-app"},
	}

	for _, c := range casos {
		t.Run(c.repo, func(t *testing.T) {
			if app := nombreApp(c.repo); app != c.app {
				t.Errorf("nombreApp(%q) = %q, se esperaba %q", c.repo, app, c.app)
			}
			if quiero := "mh/" + c.app + ":abc"; nombreImagen(c.repo, "abc") != quiero {
				t.Errorf("nombreImagen = %q, se esperaba %q", nombreImagen(c.repo, "abc"), quiero)
			}
		})
	}
}

// --- MH-15: la secuencia de desplegarImagen ------------------------------

func opcionesDePrueba() opcionesDeploy {
	return opcionesDeploy{
		repo:            "app",
		adminCaddy:      adminCaddyPorDefecto,
		dominioBase:     dominioBasePorDefecto,
		hostsReservados: hostsReservadosPorDefecto,
	}
}

func TestDesplegarImagenPublicaLaRuta(t *testing.T) {
	d := &dockerFalso{salidaInspect: `{"8080/tcp":{}}`, idCreado: "4f1b2c3d4e5f6a7b"}
	d.instalar(t)

	var publicada rutaCaddy
	lineas, err := desplegarImagen("mh/app:abc", "app", "app.juanrz24.dev", opcionesDePrueba(),
		func(r rutaCaddy) error { publicada = r; return nil })
	if err != nil {
		t.Fatalf("desplegarImagen dio error: %v", err)
	}

	if verbos := strings.Join(d.verbos(), ","); verbos != "image,create,start" {
		t.Errorf("verbos = %s, se esperaba image,create,start", verbos)
	}

	valores := map[string]string{}
	for _, l := range lineas {
		clave, valor, _ := strings.Cut(l, "=")
		valores[clave] = valor
	}

	// El upstream sale del mismo puerto que imprime MH-13, no de otro camino.
	if dial := publicada.Handle[0].Upstreams[0].Dial; dial != valores["address"] {
		t.Errorf("dial = %q, se esperaba el address= de la salida (%q)", dial, valores["address"])
	}
	if valores["host"] != "app.juanrz24.dev" || valores["url"] != "https://app.juanrz24.dev" {
		t.Errorf("host/url = %q/%q, se esperaba app.juanrz24.dev", valores["host"], valores["url"])
	}
	if publicada.Match[0].Host[0] != valores["host"] {
		t.Errorf("la ruta publica %q y la salida dice %q", publicada.Match[0].Host[0], valores["host"])
	}
	if publicada.ID != "mh-app" {
		t.Errorf("@id = %q, se esperaba mh-app", publicada.ID)
	}
	// El -p del create tiene que llevar el mismo puerto del host.
	if !strings.Contains(strings.Join(d.llamadas[1], " "), valores["address"]+":8080/tcp") {
		t.Errorf("docker create = %v, se esperaba publicar %s:8080/tcp", d.llamadas[1], valores["address"])
	}
}

// El rechazo del protocolo cae justo despues de la inspeccion y antes de
// create y start: no se deja un contenedor arriba que nadie va a rutear.
func TestDesplegarImagenUdpNoCreaContenedor(t *testing.T) {
	d := &dockerFalso{salidaInspect: `{"53/udp":{}}`, idCreado: "no-deberia-crearse"}
	d.instalar(t)

	publicadas := 0
	_, err := desplegarImagen("mh/dns:abc", "dns", "dns.juanrz24.dev", opcionesDePrueba(),
		func(rutaCaddy) error { publicadas++; return nil })
	if err == nil {
		t.Fatal("una imagen que solo expone udp deberia fallar")
	}
	for _, trozo := range []string{"53/udp", "HTTP", "tcp"} {
		if !strings.Contains(err.Error(), trozo) {
			t.Errorf("error = %q, deberia contener %q", err, trozo)
		}
	}

	for _, verbo := range d.verbos() {
		if verbo == "create" || verbo == "start" {
			t.Errorf("se llamo a docker %s: no tendria que haber contenedor", verbo)
		}
	}
	if publicadas != 0 {
		t.Error("no se tendria que haber intentado publicar la ruta")
	}
}

// MH-13 sigue sabiendo publicar udp en loopback: la capacidad no se toca, lo
// unico que se rechaza es la ruta de Caddy.
func TestArrancarUdpSigueFuncionando(t *testing.T) {
	d := &dockerFalso{idCreado: "abc123"}
	d.instalar(t)

	udp := puertoExpuesto{numero: 53, protocolo: "udp"}
	if _, err := dockerCrearYArrancar("mh/dns:abc", 49213, udp); err != nil {
		t.Fatalf("dockerCrearYArrancar con udp dio error: %v", err)
	}
	if quiero := "127.0.0.1:49213:53/udp"; especificacionPublicacion(49213, udp) != quiero {
		t.Errorf("especificacionPublicacion = %q, se esperaba %q",
			especificacionPublicacion(49213, udp), quiero)
	}
}

// Si la ruta no se publica, el contenedor ya esta arriba: el id tiene que
// salir en el error para que se pueda encontrar.
func TestDesplegarImagenNombraElContenedorSiFallaLaPublicacion(t *testing.T) {
	d := &dockerFalso{salidaInspect: `{"8080/tcp":{}}`, idCreado: "4f1b2c3d4e5f6a7bffff"}
	d.instalar(t)

	_, err := desplegarImagen("mh/app:abc", "app", "app.juanrz24.dev", opcionesDePrueba(),
		func(rutaCaddy) error { return errors.New("Caddy rechazo la ruta (400 Bad Request): nope") })
	if err == nil {
		t.Fatal("un fallo al publicar deberia dar error")
	}
	for _, trozo := range []string{"4f1b2c3d4e5f", "app.juanrz24.dev", "nope"} {
		if !strings.Contains(err.Error(), trozo) {
			t.Errorf("error = %q, deberia contener %q", err, trozo)
		}
	}
}

// El cliente de verdad contra el Caddy falso, por la misma puerta que usa el
// deploy: la ruta acaba delante del respaldo.
func TestDesplegarImagenContraCaddyFalso(t *testing.T) {
	d := &dockerFalso{salidaInspect: `{"3000/tcp":{}}`, idCreado: "abcdef123456"}
	d.instalar(t)
	falso, caddy := caddyDePrueba(t, configConRutas(t, rutaRespaldoDePrueba()))

	if _, err := desplegarImagen("mh/app:abc", "app", "app.juanrz24.dev", opcionesDePrueba(),
		caddy.publicarRutaAntesDelRespaldo); err != nil {
		t.Fatalf("desplegarImagen dio error: %v", err)
	}

	ids := falso.ids(t)
	if len(ids) != 2 || ids[0] != "mh-app" || ids[1] != "mh-respaldo-404" {
		t.Fatalf("orden = %v, se esperaba [mh-app mh-respaldo-404]", ids)
	}
}

// --- MH-14: asegurar la forma del array antes de insertar ----------------

// iguales compara dos listas de texto, que es lo que hacen falta para afirmar
// la secuencia de peticiones.
func iguales(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// Sin el array, el PUT sobre routes/0 se cae con un 500 que no menciona ningun
// array (medido en Caddy 2.10.0, y dejando la config intacta). Por eso mh lee la
// config, crea lo que falte y solo entonces inserta; y lo hace igual en todos
// los casos, tambien cuando el PUT iba a funcionar por si solo.
func TestPublicarRutaAseguraLaFormaAntesDeInsertar(t *testing.T) {
	casos := []struct {
		nombre    string
		config    func(*testing.T) map[string]any
		secuencia []string
		// cuerpoCreacion es lo que tiene que llevar la peticion que crea la
		// forma, cuando hay alguna.
		cuerpoCreacion string
	}{
		{
			nombre:    "routes ya es un array vacio: no hay nada que crear",
			config:    func(t *testing.T) map[string]any { return configConRutas(t) },
			secuencia: []string{"GET /config/", "PUT " + rutasDeSrv0 + "/0"},
		},
		{
			nombre:    "routes ya tiene rutas: tampoco se toca",
			config:    func(t *testing.T) map[string]any { return configConRutas(t, rutaRespaldoDePrueba()) },
			secuencia: []string{"GET /config/", "PUT " + rutasDeSrv0 + "/0"},
		},
		{
			nombre:         "sin la clave routes: se crea el array vacio",
			config:         func(*testing.T) map[string]any { return configSinRutas() },
			secuencia:      []string{"GET /config/", "PUT " + rutasDeSrv0, "PUT " + rutasDeSrv0 + "/0"},
			cuerpoCreacion: "[]",
		},
		{
			// La clave existe y vale null: crearla daria 409 y no arreglaria
			// nada, asi que se reemplaza el valor con PATCH.
			nombre:         "routes es null: se reemplaza el valor con PATCH",
			config:         func(*testing.T) map[string]any { return configRoutesNull() },
			secuencia:      []string{"GET /config/", "PATCH " + rutasDeSrv0, "PUT " + rutasDeSrv0 + "/0"},
			cuerpoCreacion: "[]",
		},
		{
			nombre:         "sin srv0: se crea el servidor con su array vacio",
			config:         func(*testing.T) map[string]any { return configSinServidor() },
			secuencia:      []string{"GET /config/", "PUT " + servidorDeSrv0, "PUT " + rutasDeSrv0 + "/0"},
			cuerpoCreacion: `{"routes":[]}`,
		},
		{
			nombre:         "sin ninguna config cargada",
			config:         func(*testing.T) map[string]any { return nil },
			secuencia:      []string{"GET /config/", "PUT " + servidorDeSrv0, "PUT " + rutasDeSrv0 + "/0"},
			cuerpoCreacion: `{"routes":[]}`,
		},
	}

	for _, c := range casos {
		t.Run(c.nombre, func(t *testing.T) {
			falso, caddy := caddyDePrueba(t, c.config(t))
			// El aviso de crear el servidor tiene sus propios tests; aqui solo
			// ensuciaria la salida.
			caddy.avisos = io.Discard

			if err := caddy.publicarRutaAntesDelRespaldo(
				rutaDeApp("app", "app.juanrz24.dev", "127.0.0.1:49213")); err != nil {
				t.Fatalf("publicarRutaAntesDelRespaldo dio error: %v", err)
			}

			if !iguales(falso.secuencia(), c.secuencia) {
				t.Fatalf("secuencia = %v, se esperaba %v", falso.secuencia(), c.secuencia)
			}
			// Se lee primero y se escribe despues, nunca al reves.
			if falso.peticiones[0].metodo != http.MethodGet {
				t.Errorf("la primera peticion fue %s: la forma se asegura antes de escribir",
					falso.peticiones[0].metodo)
			}
			if c.cuerpoCreacion != "" && falso.peticiones[1].cuerpo != c.cuerpoCreacion {
				t.Errorf("cuerpo de la creacion = %q, se esperaba %q",
					falso.peticiones[1].cuerpo, c.cuerpoCreacion)
			}

			// Y en los cinco casos routes acaba siendo un array de verdad con
			// la ruta de la app delante.
			ids := falso.ids(t)
			if len(ids) == 0 || ids[0] != "mh-app" {
				t.Errorf("ids = %v, se esperaba mh-app al principio", ids)
			}
		})
	}
}

// Si routes esta pero no es un array, no se escribe encima: se para.
func TestPublicarRutaNoEscribeSiRoutesTieneFormaRara(t *testing.T) {
	casos := []struct {
		nombre, tipo string
		valor        any
	}{
		{"un objeto", "un objeto", map[string]any{"0": map[string]any{"@id": "mh-otra"}}},
		{"una cadena", "una cadena", "ni idea"},
		{"un numero", "un numero", 7.0},
	}

	for _, c := range casos {
		t.Run(c.nombre, func(t *testing.T) {
			config := configSinRutas()
			servidores, _ := mapaEn(config, "apps", "http", "servers")
			servidores[servidorCaddyPorDefecto].(map[string]any)["routes"] = c.valor
			falso, caddy := caddyDePrueba(t, config)

			err := caddy.publicarRutaAntesDelRespaldo(rutaDeApp("app", "app.juanrz24.dev", "127.0.0.1:1"))
			if err == nil {
				t.Fatal("con routes de otra forma habria que parar, no escribir encima")
			}
			for _, trozo := range []string{"forma inesperada", c.tipo, "no va a escribir encima"} {
				if !strings.Contains(err.Error(), trozo) {
					t.Errorf("error = %q, deberia contener %q", err, trozo)
				}
			}

			// Lo importante: no se mando ninguna escritura.
			if quiero := []string{"GET /config/"}; !iguales(falso.secuencia(), quiero) {
				t.Errorf("secuencia = %v, se esperaba solo %v: no se puede escribir nada",
					falso.secuencia(), quiero)
			}
		})
	}
}

// El otro lado del hallazgo, medido contra Caddy 2.10.0: sin asegurar la forma,
// el PUT a pelo sobre routes/0 con la clave ausente da un 500 que no menciona
// el array, y la config se queda intacta. Queda escrito aqui para fijar de que
// protege la guarda, y que lo que protege es el mensaje y el deploy, no una
// config corrupta.
func TestPutDirectoSobreRoutesAusenteDaUn500YNoTocaLaConfig(t *testing.T) {
	falso, caddy := caddyDePrueba(t, configSinRutas())
	antes := fmt.Sprintf("%v", falso.config)

	cuerpo, err := json.Marshal(rutaDeApp("app", "app.juanrz24.dev", "127.0.0.1:49213"))
	if err != nil {
		t.Fatalf("Marshal dio error: %v", err)
	}
	req, err := http.NewRequest(http.MethodPut, caddy.urlInsertarAlPrincipio(), bytes.NewReader(cuerpo))
	if err != nil {
		t.Fatalf("NewRequest dio error: %v", err)
	}
	resp, err := clienteHTTP.Do(req)
	if err != nil {
		t.Fatalf("PUT dio error: %v", err)
	}
	defer resp.Body.Close()
	crudo, _ := io.ReadAll(resp.Body)

	if resp.StatusCode != http.StatusInternalServerError {
		t.Errorf("estado = %d, se esperaba 500", resp.StatusCode)
	}
	// El mensaje no dice en ningun momento que falte un array: de ahi lo de
	// criptico.
	if !strings.Contains(string(crudo), "caddyhttp.RouteList") {
		t.Errorf("cuerpo = %s, se esperaba el error de RouteList", crudo)
	}
	if despues := fmt.Sprintf("%v", falso.config); despues != antes {
		t.Errorf("la config cambio:\nantes:   %s\ndespues: %s", antes, despues)
	}

	// Y con la guarda, el mismo Caddy acepta el deploy.
	if err := caddy.publicarRutaAntesDelRespaldo(
		rutaDeApp("app", "app.juanrz24.dev", "127.0.0.1:49213")); err != nil {
		t.Fatalf("con la guarda deberia funcionar: %v", err)
	}
	if ids := falso.ids(t); len(ids) != 1 || ids[0] != "mh-app" {
		t.Errorf("ids = %v, se esperaba [mh-app]", ids)
	}
}

// Un 409 al crear no se da por bueno: dice que la clave estaba, no que tenga
// la forma que hace falta. Asi que se vuelve a leer la config y se reclasifica.
// Si fue una carrera con otro deploy, la segunda lectura ya ve el array y el
// deploy sale bien; lo que no puede pasar es seguir adelante dando la forma por
// hecha, que es lo que dejaba "routes": null cayendo en el 500 de RouteList.
func TestPublicarRutaReleeLaConfigSiHay409(t *testing.T) {
	casos := []struct {
		nombre    string
		vista     map[string]any
		secuencia []string
	}{
		{
			nombre: "el servidor lo creo otro deploy entre el GET y el PUT",
			vista:  configSinServidor(),
			secuencia: []string{
				"GET /config/", "PUT " + servidorDeSrv0,
				"GET /config/", "PUT " + rutasDeSrv0 + "/0",
			},
		},
		{
			nombre: "el array de rutas lo creo otro deploy",
			vista:  configSinRutas(),
			secuencia: []string{
				"GET /config/", "PUT " + rutasDeSrv0,
				"GET /config/", "PUT " + rutasDeSrv0 + "/0",
			},
		},
	}

	for _, c := range casos {
		t.Run(c.nombre, func(t *testing.T) {
			falso, caddy := caddyDePrueba(t, configConRutas(t))
			caddy.avisos = io.Discard
			// El primer GET ve una config vieja; el arbol de verdad ya tiene la
			// clave, asi que el PUT de creacion choca con un 409. El segundo
			// GET ya ve la de verdad.
			falso.vistasGet = []map[string]any{c.vista}

			if err := caddy.publicarRutaAntesDelRespaldo(
				rutaDeApp("app", "app.juanrz24.dev", "127.0.0.1:49213")); err != nil {
				t.Fatalf("tras releer, la carrera deberia acabar bien: %v", err)
			}
			if !iguales(falso.secuencia(), c.secuencia) {
				t.Fatalf("secuencia = %v, se esperaba %v", falso.secuencia(), c.secuencia)
			}
			if ids := falso.ids(t); len(ids) != 1 || ids[0] != "mh-app" {
				t.Errorf("ids = %v, se esperaba [mh-app]", ids)
			}
		})
	}
}

// El caso de "routes": null entero, medido contra el Caddy real: la clave
// existe, el PUT de creacion daria 409 y el array seguiria sin estar. Con el
// PATCH queda en [] y la insercion funciona.
func TestPublicarRutaConRoutesNull(t *testing.T) {
	falso, caddy := caddyDePrueba(t, configRoutesNull())

	if err := caddy.publicarRutaAntesDelRespaldo(
		rutaDeApp("app", "app.juanrz24.dev", "127.0.0.1:49213")); err != nil {
		t.Fatalf("con routes null el deploy deberia salir bien: %v", err)
	}

	quiero := []string{"GET /config/", "PATCH " + rutasDeSrv0, "PUT " + rutasDeSrv0 + "/0"}
	if !iguales(falso.secuencia(), quiero) {
		t.Fatalf("secuencia = %v, se esperaba %v", falso.secuencia(), quiero)
	}
	// Y routes acaba siendo un array de verdad, no un objeto ni un null.
	if ids := falso.ids(t); len(ids) != 1 || ids[0] != "mh-app" {
		t.Errorf("ids = %v, se esperaba [mh-app]", ids)
	}
}

// Y el PUT a pelo sobre routes/0 con routes: null se cae con el mismo 500
// criptico: es el estado que la primera version de la guarda no arreglaba.
func TestPutDirectoConRoutesNullDaUn500(t *testing.T) {
	_, caddy := caddyDePrueba(t, configRoutesNull())

	cuerpo, err := json.Marshal(rutaDeApp("app", "app.juanrz24.dev", "127.0.0.1:49213"))
	if err != nil {
		t.Fatalf("Marshal dio error: %v", err)
	}
	req, err := http.NewRequest(http.MethodPut, caddy.urlInsertarAlPrincipio(), bytes.NewReader(cuerpo))
	if err != nil {
		t.Fatalf("NewRequest dio error: %v", err)
	}
	resp, err := clienteHTTP.Do(req)
	if err != nil {
		t.Fatalf("PUT dio error: %v", err)
	}
	defer resp.Body.Close()
	crudo, _ := io.ReadAll(resp.Body)

	if resp.StatusCode != http.StatusInternalServerError {
		t.Errorf("estado = %d, se esperaba 500", resp.StatusCode)
	}
	if !strings.Contains(string(crudo), "caddyhttp.RouteList") {
		t.Errorf("cuerpo = %s, se esperaba el error de RouteList", crudo)
	}
}

// Un PUT sobre una clave que existe da 409 aunque valga null: el Caddy real
// mira si la clave esta, no lo que vale. Si el doble contestara 200 aqui, el
// caso de routes null se quedaria verde con el bug dentro.
func TestElFalsoDa409SobreUnaClaveQueValeNull(t *testing.T) {
	_, caddy := caddyDePrueba(t, configRoutesNull())

	req, err := http.NewRequest(http.MethodPut, caddy.urlRutas(), strings.NewReader("[]"))
	if err != nil {
		t.Fatalf("NewRequest dio error: %v", err)
	}
	resp, err := clienteHTTP.Do(req)
	if err != nil {
		t.Fatalf("PUT dio error: %v", err)
	}
	defer resp.Body.Close()
	crudo, _ := io.ReadAll(resp.Body)

	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("estado = %d, se esperaba 409 sobre una clave que ya existe", resp.StatusCode)
	}
	if !strings.Contains(string(crudo), "key already exists") {
		t.Errorf("cuerpo = %s, se esperaba el 409 de key already exists", crudo)
	}
}

// Un servidor que existe y no es un objeto acaba en el mensaje de forma
// inesperada, no en un "invalid traversal path" al insertar.
func TestPublicarRutaConServidorQueNoEsObjeto(t *testing.T) {
	falso, caddy := caddyDePrueba(t, configServidorRaro())

	err := caddy.publicarRutaAntesDelRespaldo(rutaDeApp("app", "app.juanrz24.dev", "127.0.0.1:1"))
	if err == nil {
		t.Fatal("un servidor que no es un objeto deberia parar el deploy")
	}
	for _, trozo := range []string{"forma inesperada", "una cadena", "en vez de un objeto",
		"no va a escribir encima", "servers/" + servidorCaddyPorDefecto} {
		if !strings.Contains(err.Error(), trozo) {
			t.Errorf("error = %q, deberia contener %q", err, trozo)
		}
	}
	// Y no se escribe nada: ni se intenta crear el servidor.
	if quiero := []string{"GET /config/"}; !iguales(falso.secuencia(), quiero) {
		t.Errorf("secuencia = %v, se esperaba solo %v", falso.secuencia(), quiero)
	}
}

// Si la config cambia cada vez que se lee, la guarda se rinde con un mensaje
// que lo dice, en vez de dar vueltas sin fin.
func TestPublicarRutaSeRindeSiLaFormaNoSeEstabiliza(t *testing.T) {
	falso, caddy := caddyDePrueba(t, configConRutas(t))
	caddy.avisos = io.Discard
	// Todos los GET ven que falta el array; el arbol de verdad lo tiene, asi
	// que cada PUT de creacion choca con un 409.
	falso.vistasGet = []map[string]any{
		configSinRutas(), configSinRutas(), configSinRutas(), configSinRutas(),
	}

	err := caddy.publicarRutaAntesDelRespaldo(rutaDeApp("app", "app.juanrz24.dev", "127.0.0.1:1"))
	if err == nil {
		t.Fatal("si la forma no se estabiliza, habria que parar")
	}
	if !strings.Contains(err.Error(), "lecturas de la config") {
		t.Errorf("error = %q, deberia decir que no se estabilizo", err)
	}
	// Tres lecturas, dos intentos de arreglo, y nunca el PUT del indice 0.
	quiero := []string{
		"GET /config/", "PUT " + rutasDeSrv0,
		"GET /config/", "PUT " + rutasDeSrv0,
		"GET /config/",
	}
	if !iguales(falso.secuencia(), quiero) {
		t.Errorf("secuencia = %v, se esperaba %v", falso.secuencia(), quiero)
	}
}

// Un 409 en el PUT de la ruta en si no es exito: ahi no se estaba creando una
// clave, se estaba insertando en el array.
func TestPublicarRutaNoSeTragaUn409AlInsertar(t *testing.T) {
	falso, caddy := caddyDePrueba(t, configConRutas(t))
	// Clavado en el PUT que inserta: ahi un 409 no es "ya estaba la clave",
	// porque no se estaba creando ninguna.
	falso.falloEn = map[string]falloFalso{
		"PUT " + rutasDeSrv0 + "/0": {estado: http.StatusConflict, cuerpo: `{"error":"algo choco"}`},
	}

	err := caddy.publicarRutaAntesDelRespaldo(rutaDeApp("app", "app.juanrz24.dev", "127.0.0.1:1"))
	if err == nil {
		t.Fatal("un 409 al insertar tiene que seguir siendo un error")
	}
	if !strings.Contains(err.Error(), "algo choco") {
		t.Errorf("error = %q, deberia traer el motivo de Caddy", err)
	}
}

// Crear el servidor desde cero deja una ruta colgada de algo que no escucha en
// ningun sitio, asi que hay que avisar y decir como apuntar al servidor real.
func TestAvisaAlCrearElServidor(t *testing.T) {
	var avisos bytes.Buffer
	falso, caddy := caddyDePrueba(t, configSinServidor())
	caddy.avisos = &avisos

	if err := caddy.publicarRutaAntesDelRespaldo(
		rutaDeApp("app", "app.juanrz24.dev", "127.0.0.1:49213")); err != nil {
		t.Fatalf("publicarRutaAntesDelRespaldo dio error: %v", err)
	}
	// El aviso no impide el deploy: la ruta queda publicada.
	if ids := falso.ids(t); len(ids) != 1 || ids[0] != "mh-app" {
		t.Errorf("ids = %v, se esperaba [mh-app]", ids)
	}

	for _, trozo := range []string{"srv0", "listen", "--caddy-server", envServidorCaddy} {
		if !strings.Contains(avisos.String(), trozo) {
			t.Errorf("aviso = %q, deberia contener %q", avisos.String(), trozo)
		}
	}
}

// Si el servidor ya estaba, no hay nada que avisar.
func TestNoAvisaSiElServidorYaEstaba(t *testing.T) {
	var avisos bytes.Buffer
	_, caddy := caddyDePrueba(t, configConRutas(t))
	caddy.avisos = &avisos

	if err := caddy.publicarRutaAntesDelRespaldo(
		rutaDeApp("app", "app.juanrz24.dev", "127.0.0.1:49213")); err != nil {
		t.Fatalf("publicarRutaAntesDelRespaldo dio error: %v", err)
	}
	if avisos.Len() != 0 {
		t.Errorf("aviso = %q, se esperaba ninguno", avisos.String())
	}
}

// El nombre del servidor es configurable: un Caddyfile con sitios en puertos
// distintos da srv1, srv2..., y mh tiene que poder apuntar al que sea.
func TestServidorCaddyConfigurable(t *testing.T) {
	limpiarEntornoMH(t)
	t.Setenv(envServidorCaddy, "")

	o, err := parsearDeploy([]string{"--caddy-server", "srv2", "app"})
	if err != nil {
		t.Fatalf("parsearDeploy dio error: %v", err)
	}
	if o.servidorCaddy != "srv2" {
		t.Fatalf("servidorCaddy = %q, se esperaba srv2", o.servidorCaddy)
	}

	// Y la URL que se usa es la de ese servidor, no la de srv0.
	falso := &caddyFalso{config: nil}
	srv := httptest.NewServer(falso)
	t.Cleanup(srv.Close)
	caddy := nuevoClienteCaddy(strings.TrimPrefix(srv.URL, "http://"), o.servidorCaddy)
	caddy.avisos = io.Discard

	if err := caddy.publicarRutaAntesDelRespaldo(
		rutaDeApp("app", "app.juanrz24.dev", "127.0.0.1:1")); err != nil {
		t.Fatalf("publicarRutaAntesDelRespaldo dio error: %v", err)
	}
	for _, p := range falso.secuencia() {
		if strings.Contains(p, "/servers/srv0") {
			t.Errorf("se hablo de srv0 habiendo pedido srv2: %v", falso.secuencia())
		}
	}
	if quiero := "PUT /config/apps/http/servers/srv2/routes/0"; falso.secuencia()[len(falso.secuencia())-1] != quiero {
		t.Errorf("ultima peticion = %q, se esperaba %q", falso.secuencia()[len(falso.secuencia())-1], quiero)
	}
}

func TestServidorCaddyDeLaVariableYRechazos(t *testing.T) {
	t.Run("acepta los que valen", func(t *testing.T) {
		for _, bueno := range []string{"srv0", "srv12", "mi-servidor", "mi_servidor", "a"} {
			if err := comprobarServidorCaddy(bueno); err != nil {
				t.Errorf("comprobarServidorCaddy(%q) dio error: %v", bueno, err)
			}
		}
	})

	// La funcion rechaza todo lo que no este en la lista blanca. Por la bandera
	// algunos no llegan, porque resolverAjuste recorta los espacios antes.
	t.Run("la funcion rechaza lo de fuera de la lista blanca", func(t *testing.T) {
		for _, malo := range []string{"", "..", ".", "srv0/routes", "srv 0", "a#b", "a?b",
			"srv0.", "a:b", "a%2Fb", "SRV0", "srv0@casa", "srv0" + "\n", "srv0" + "\t"} {
			if err := comprobarServidorCaddy(malo); err == nil {
				t.Errorf("comprobarServidorCaddy(%q) no dio error", malo)
			}
		}
	})

	t.Run("de la variable", func(t *testing.T) {
		limpiarEntornoMH(t)
		t.Setenv(envServidorCaddy, "srv7")
		o, err := parsearDeploy([]string{"app"})
		if err != nil {
			t.Fatalf("parsearDeploy dio error: %v", err)
		}
		if o.servidorCaddy != "srv7" {
			t.Errorf("servidorCaddy = %q, se esperaba srv7", o.servidorCaddy)
		}
	})

	t.Run("por defecto", func(t *testing.T) {
		limpiarEntornoMH(t)
		t.Setenv(envServidorCaddy, "")
		o, err := parsearDeploy([]string{"app"})
		if err != nil {
			t.Fatalf("parsearDeploy dio error: %v", err)
		}
		if o.servidorCaddy != servidorCaddyPorDefecto {
			t.Errorf("servidorCaddy = %q, se esperaba %q", o.servidorCaddy, servidorCaddyPorDefecto)
		}
	})

	// El nombre va metido en la URL de la API: con una barra dentro, la
	// peticion iria a otro sitio.
	// Lista blanca: ".." es el que importa, porque un path con ".." se
	// normaliza en vez de rechazarse y la escritura acabaria en otro sitio.
	for _, malo := range []string{"", "..", ".", "srv0/routes", "srv 0", "a#b", "a?b",
		"srv0.", "a:b", "a%2Fb", "SRV0"} {
		t.Run("rechaza "+malo, func(t *testing.T) {
			limpiarEntornoMH(t)
			t.Setenv(envServidorCaddy, "")
			if _, err := parsearDeploy([]string{"--caddy-server", malo, "app"}); err == nil {
				t.Errorf("--caddy-server %q deberia fallar", malo)
			}
		})
	}
}

// El dominio base se valida como el nombre de la app: si no, "foo bar" da el
// host "app.foo bar" y un matcher al que no llega nadie.
func TestComprobarDominioBase(t *testing.T) {
	for _, base := range []string{"juanrz24.dev", "ejemplo.test", "a.b.c.dev", "local", "juanrz24.dev."} {
		if err := comprobarDominioBase(base); err != nil {
			t.Errorf("comprobarDominioBase(%q) dio error: %v", base, err)
		}
	}
	for _, base := range []string{"", "foo bar", "foo_bar.dev", "-foo.dev", "foo-.dev", "foo..dev", ".dev",
		"foo/bar.dev", strings.Repeat("a", 64) + ".dev"} {
		if err := comprobarDominioBase(base); err == nil {
			t.Errorf("comprobarDominioBase(%q) no dio error", base)
		}
	}
}

func TestParsearDeployRechazaDominioBaseInvalido(t *testing.T) {
	limpiarEntornoMH(t)
	_, err := parsearDeploy([]string{"--base-domain", "foo bar", "app"})
	if err == nil {
		t.Fatal("un --base-domain con un espacio deberia fallar")
	}
	if !strings.Contains(err.Error(), "foo bar") {
		t.Errorf("error = %q, deberia nombrar el dominio", err)
	}
}

func TestFormaDeLasRutas(t *testing.T) {
	conRoutes := func(v any) map[string]any {
		return map[string]any{"apps": map[string]any{"http": map[string]any{
			"servers": map[string]any{servidorCaddyPorDefecto: map[string]any{"routes": v}},
		}}}
	}

	casos := []struct {
		nombre string
		config map[string]any
		forma  formaRutas
	}{
		{"array vacio", conRoutes([]any{}), rutasListas},
		{"array con cosas", conRoutes([]any{map[string]any{}}), rutasListas},
		{"routes null", conRoutes(nil), rutasNull},
		{"routes objeto", conRoutes(map[string]any{"0": map[string]any{}}), rutasRaras},
		{"routes cadena", conRoutes("x"), rutasRaras},
		{"sin la clave routes", configSinRutas(), rutasSinClave},
		{"sin srv0", configSinServidor(), rutasSinServidor},
		{"sin config", nil, rutasSinServidor},
		{"sin apps", map[string]any{}, rutasSinServidor},
		{"apps no es objeto", map[string]any{"apps": "x"}, rutasSinServidor},
		{"srv0 no es objeto", configServidorRaro(), servidorRaro},
		{"srv0 es un numero", map[string]any{"apps": map[string]any{"http": map[string]any{
			"servers": map[string]any{servidorCaddyPorDefecto: 7.0}}}}, servidorRaro},
		{"srv0 null cuenta como que no esta", map[string]any{"apps": map[string]any{"http": map[string]any{
			"servers": map[string]any{servidorCaddyPorDefecto: nil}}}}, rutasSinServidor},
	}

	for _, c := range casos {
		t.Run(c.nombre, func(t *testing.T) {
			if forma, _ := formaDeLasRutas(c.config, servidorCaddyPorDefecto); forma != c.forma {
				t.Errorf("formaDeLasRutas = %d, se esperaba %d", forma, c.forma)
			}
		})
	}
}

// Un fallo al asegurar la forma para el deploy ahi: no se intenta insertar en
// un array que no se sabe si existe.
func TestPublicarRutaParaSiFallaLaCreacion(t *testing.T) {
	falso, caddy := caddyDePrueba(t, configSinRutas())
	falso.falloEn = map[string]falloFalso{
		"PUT " + rutasDeSrv0: {
			estado: http.StatusInternalServerError,
			cuerpo: `{"error":"loading new config: algo se rompio al crear routes"}`,
		},
	}

	err := caddy.publicarRutaAntesDelRespaldo(rutaDeApp("app", "app.juanrz24.dev", "127.0.0.1:1"))
	if err == nil {
		t.Fatal("si no se puede asegurar la forma, publicar deberia fallar")
	}
	if !strings.Contains(err.Error(), "algo se rompio al crear routes") {
		t.Errorf("error = %q, deberia traer el motivo de Caddy", err)
	}
	// La lectura y el intento de creacion, y nada mas: no se llega al PUT del
	// indice 0.
	if quiero := []string{"GET /config/", "PUT " + rutasDeSrv0}; !iguales(falso.secuencia(), quiero) {
		t.Errorf("secuencia = %v, se esperaba %v: no se puede insertar sin array", falso.secuencia(), quiero)
	}
}

// Si no se puede leer la config, se dice que fue leyendo la config: es el
// primer paso y conviene que el mensaje lo situe.
func TestPublicarRutaDiceCuandoFallaLaLecturaDeLaConfig(t *testing.T) {
	falso, caddy := caddyDePrueba(t, configConRutas(t))
	falso.falloEn = map[string]falloFalso{
		"GET /config/": {estado: http.StatusInternalServerError, cuerpo: `{"error":"no se puede leer"}`},
	}

	err := caddy.publicarRutaAntesDelRespaldo(rutaDeApp("app", "app.juanrz24.dev", "127.0.0.1:1"))
	if err == nil {
		t.Fatal("si falla el GET, publicar deberia fallar")
	}
	for _, trozo := range []string{"la lectura de la config", "no se puede leer"} {
		if !strings.Contains(err.Error(), trozo) {
			t.Errorf("error = %q, deberia contener %q", err, trozo)
		}
	}
	if quiero := []string{"GET /config/"}; !iguales(falso.secuencia(), quiero) {
		t.Errorf("secuencia = %v, se esperaba solo %v", falso.secuencia(), quiero)
	}
}

// Caddy puede contestar una config que no sea un objeto JSON; eso se dice, no
// se interpreta.
func TestPublicarRutaConConfigQueNoEsUnObjeto(t *testing.T) {
	falso, caddy := caddyDePrueba(t, configConRutas(t))
	falso.falloEn = map[string]falloFalso{
		"GET /config/": {estado: http.StatusOK, cuerpo: `"ni idea"`},
	}

	err := caddy.publicarRutaAntesDelRespaldo(rutaDeApp("app", "app.juanrz24.dev", "127.0.0.1:1"))
	if err == nil {
		t.Fatal("una config que no es un objeto deberia dar error")
	}
	if !strings.Contains(err.Error(), "no es un objeto JSON") {
		t.Errorf("error = %q, deberia decir que la config no es un objeto", err)
	}
}

// Una config null (Caddy sin nada cargado) no es un error: se crea el servidor.
func TestPublicarRutaConConfigNull(t *testing.T) {
	falso, caddy := caddyDePrueba(t, nil)
	caddy.avisos = io.Discard

	if err := caddy.publicarRutaAntesDelRespaldo(
		rutaDeApp("app", "app.juanrz24.dev", "127.0.0.1:49213")); err != nil {
		t.Fatalf("una config null deberia poder arrancarse: %v", err)
	}
	if ids := falso.ids(t); len(ids) != 1 || ids[0] != "mh-app" {
		t.Errorf("ids = %v, se esperaba [mh-app]", ids)
	}
}

// Si la publicacion falla, el contenedor queda arriba: las lineas clave=valor
// se devuelven igualmente (ejecutarDeploy las saca por stderr) y el id COMPLETO
// va en el error, para que quien limpie no tenga que hacer docker ps.
func TestDesplegarImagenDaLasLineasSiFallaLaPublicacion(t *testing.T) {
	const idCompleto = "4f1b2c3d4e5f6a7b8c9d0e1f2a3b4c5d6e7f8a9b0c1d2e3f4a5b6c7d8e9f0a1b"
	d := &dockerFalso{salidaInspect: `{"8080/tcp":{}}`, idCreado: idCompleto}
	d.instalar(t)

	lineas, err := desplegarImagen("mh/app:abc", "app", "app.juanrz24.dev", opcionesDePrueba(),
		func(rutaCaddy) error { return errors.New("Caddy rechazo la ruta (400 Bad Request): nope") })
	if err == nil {
		t.Fatal("un fallo al publicar deberia dar error")
	}

	// El id completo, no el corto: con el corto hay que ir a buscarlo.
	if !strings.Contains(err.Error(), idCompleto) {
		t.Errorf("error = %q, deberia llevar el id completo %s", err, idCompleto)
	}
	for _, trozo := range []string{"app.juanrz24.dev", "docker rm -f", "nope"} {
		if !strings.Contains(err.Error(), trozo) {
			t.Errorf("error = %q, deberia contener %q", err, trozo)
		}
	}

	// Y las lineas vienen igual, con el contenedor que quedo arriba.
	if len(lineas) == 0 {
		t.Fatal("sin lineas, del contenedor huerfano no queda rastro parseable")
	}
	juntas := strings.Join(lineas, "\n")
	for _, trozo := range []string{"container_id=" + idCompleto, "host=app.juanrz24.dev", "address=127.0.0.1:"} {
		if !strings.Contains(juntas, trozo) {
			t.Errorf("lineas = %q, deberian contener %q", juntas, trozo)
		}
	}
}
