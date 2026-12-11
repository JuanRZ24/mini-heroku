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

// caddyFalso imita la parte de la API admin de Caddy que toca este PR: un
// array de rutas sobre el que un POST ANADE AL FINAL y un PUT sobre un indice
// INSERTA en esa posicion. Modelar las dos semanticas, y no solo contestar
// 200, es lo que deja que el test note el orden resultante y, con el, si se
// hubiera elegido el verbo equivocado.
type caddyFalso struct {
	rutas      []rutaCaddy
	peticiones []peticionFalsa
	// estado y cuerpo, si estado no es 0, hacen que se contesten tal cual,
	// para probar los errores con cuerpo.
	estado int
	cuerpo string
}

type peticionFalsa struct {
	metodo string
	ruta   string
	tipo   string
	cuerpo string
}

const rutasDeSrv0 = "/config/apps/http/servers/" + servidorCaddy + "/routes"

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

	if !strings.HasPrefix(r.URL.Path, rutasDeSrv0) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"error":"unknown config path"}`)
		return
	}
	resto := strings.TrimPrefix(r.URL.Path, rutasDeSrv0)

	var ruta rutaCaddy
	if err := json.Unmarshal(crudo, &ruta); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprintf(w, `{"error":%q}`, "json decode: "+err.Error())
		return
	}

	switch {
	case r.Method == http.MethodPost && resto == "":
		// POST sobre el array: al final.
		c.rutas = append(c.rutas, ruta)

	case r.Method == http.MethodPut && strings.HasPrefix(resto, "/"):
		// PUT sobre un indice: inserta ahi y empuja el resto.
		i, err := strconv.Atoi(strings.TrimPrefix(resto, "/"))
		if err != nil || i < 0 || i > len(c.rutas) {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"error":"invalid array index"}`)
			return
		}
		c.rutas = append(c.rutas, rutaCaddy{})
		copy(c.rutas[i+1:], c.rutas[i:])
		c.rutas[i] = ruta

	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
		_, _ = io.WriteString(w, `{"error":"method not allowed"}`)
		return
	}

	w.WriteHeader(http.StatusOK)
}

func (c *caddyFalso) ids() []string {
	var ids []string
	for _, r := range c.rutas {
		ids = append(ids, r.ID)
	}
	return ids
}

// caddyDePrueba levanta el Caddy falso y devuelve un cliente apuntado a el. La
// direccion sale del propio httptest.Server: el cliente no sabe que no esta
// hablando con Caddy.
func caddyDePrueba(t *testing.T, iniciales ...rutaCaddy) (*caddyFalso, clienteCaddy) {
	t.Helper()
	falso := &caddyFalso{rutas: iniciales}
	srv := httptest.NewServer(falso)
	t.Cleanup(srv.Close)
	return falso, nuevoClienteCaddy(strings.TrimPrefix(srv.URL, "http://"))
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
	falso, caddy := caddyDePrueba(t)

	if err := caddy.publicarRutaAntesDelRespaldo(rutaDeApp("app", "app.juanrz24.dev", "127.0.0.1:49213")); err != nil {
		t.Fatalf("publicarRutaAntesDelRespaldo dio error: %v", err)
	}

	if len(falso.peticiones) != 1 {
		t.Fatalf("peticiones = %d, se esperaba 1: %+v", len(falso.peticiones), falso.peticiones)
	}
	p := falso.peticiones[0]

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
		falso, caddy := caddyDePrueba(t, rutaRespaldoDePrueba())

		if err := caddy.publicarRutaAntesDelRespaldo(
			rutaDeApp("tareas", "tareas.juanrz24.dev", "127.0.0.1:49213")); err != nil {
			t.Fatalf("publicarRutaAntesDelRespaldo dio error: %v", err)
		}

		ids := falso.ids()
		quiero := []string{"mh-tareas", "mh-respaldo-404"}
		if len(ids) != len(quiero) || ids[0] != quiero[0] || ids[1] != quiero[1] {
			t.Fatalf("orden = %v, se esperaba %v: la ruta de la app tiene que ir ANTES del respaldo", ids, quiero)
		}
	})

	t.Run("post dejaria la app detras del respaldo", func(t *testing.T) {
		// No se llama al cliente: se hace el POST a mano sobre el mismo falso
		// para dejar escrito en un test por que el verbo no es POST.
		falso, caddy := caddyDePrueba(t, rutaRespaldoDePrueba())

		cuerpo, err := json.Marshal(rutaDeApp("tareas", "tareas.juanrz24.dev", "127.0.0.1:49213"))
		if err != nil {
			t.Fatalf("Marshal dio error: %v", err)
		}
		resp, err := http.Post(caddy.base()+rutasDeSrv0, "application/json", bytes.NewReader(cuerpo))
		if err != nil {
			t.Fatalf("POST dio error: %v", err)
		}
		defer resp.Body.Close()

		ids := falso.ids()
		if len(ids) != 2 || ids[0] != "mh-respaldo-404" {
			t.Fatalf("orden = %v, con POST se esperaba el respaldo delante", ids)
		}
	})
}

func TestPublicarRutaPropagaElMotivoDelCuerpoJSON(t *testing.T) {
	falso, caddy := caddyDePrueba(t)
	falso.estado = http.StatusBadRequest
	falso.cuerpo = `{"error":"loading new config: http.handlers.reverse_proxy: invalid dial address"}`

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
			falso, caddy := caddyDePrueba(t)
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
	falso, caddy := caddyDePrueba(t)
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

	caddy := nuevoClienteCaddy("caddy.interno:2019")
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
			if b := nuevoClienteCaddy(c.admin).base(); b != c.base {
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
	falso, caddy := caddyDePrueba(t, rutaRespaldoDePrueba())

	if _, err := desplegarImagen("mh/app:abc", "app", "app.juanrz24.dev", opcionesDePrueba(),
		caddy.publicarRutaAntesDelRespaldo); err != nil {
		t.Fatalf("desplegarImagen dio error: %v", err)
	}

	ids := falso.ids()
	if len(ids) != 2 || ids[0] != "mh-app" || ids[1] != "mh-respaldo-404" {
		t.Fatalf("orden = %v, se esperaba [mh-app mh-respaldo-404]", ids)
	}
}
