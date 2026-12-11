package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"strings"
	"syscall"
	"testing"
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
			lineas := lineasSalida("mh/app:9f2c1ab", "4f1b2c3d4e5f6a7b", 49213, c.contenedor)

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
	tcp := strings.Join(lineasSalida("i", "id", 1, puertoExpuesto{numero: 53, protocolo: "tcp"}), "\n")
	udp := strings.Join(lineasSalida("i", "id", 1, puertoExpuesto{numero: 53, protocolo: "udp"}), "\n")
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
