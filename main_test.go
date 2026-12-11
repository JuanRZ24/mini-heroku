package main

import (
	"errors"
	"fmt"
	"net"
	"strings"
	"testing"
)

// --- MH-12: parseo de --port en los dos ordenes --------------------------

func TestParsearDeploy(t *testing.T) {
	casos := []struct {
		nombre string
		args   []string
		repo   string
		puerto int
	}{
		{
			nombre: "solo repo",
			args:   []string{"https://github.com/juanrz24/app.git"},
			repo:   "https://github.com/juanrz24/app.git",
			puerto: 0,
		},
		{
			nombre: "bandera antes del repo",
			args:   []string{"--port", "8080", "https://github.com/juanrz24/app.git"},
			repo:   "https://github.com/juanrz24/app.git",
			puerto: 8080,
		},
		{
			nombre: "bandera despues del repo",
			args:   []string{"https://github.com/juanrz24/app.git", "--port", "8080"},
			repo:   "https://github.com/juanrz24/app.git",
			puerto: 8080,
		},
		{
			nombre: "bandera con igual antes del repo",
			args:   []string{"--port=3000", "app"},
			repo:   "app",
			puerto: 3000,
		},
		{
			nombre: "bandera con igual despues del repo",
			args:   []string{"app", "--port=3000"},
			repo:   "app",
			puerto: 3000,
		},
		{
			nombre: "una sola raya tambien vale",
			args:   []string{"app", "-port", "9000"},
			repo:   "app",
			puerto: 9000,
		},
		{
			nombre: "puerto limite alto",
			args:   []string{"app", "--port", "65535"},
			repo:   "app",
			puerto: 65535,
		},
	}

	for _, c := range casos {
		t.Run(c.nombre, func(t *testing.T) {
			repo, puerto, err := parsearDeploy(c.args)
			if err != nil {
				t.Fatalf("parsearDeploy(%q) dio error: %v", c.args, err)
			}
			if repo != c.repo {
				t.Errorf("repo = %q, se esperaba %q", repo, c.repo)
			}
			if puerto != c.puerto {
				t.Errorf("puerto = %d, se esperaba %d", puerto, c.puerto)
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
	}

	for _, c := range casos {
		t.Run(c.nombre, func(t *testing.T) {
			_, _, err := parsearDeploy(c.args)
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
	if _, _, err := parsearDeploy([]string{"app", "--desconocida"}); err == nil {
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
		p, err := decidirPuertoContenedor(uno, 0)
		if err != nil {
			t.Fatalf("error inesperado: %v", err)
		}
		if p != uno[0] {
			t.Errorf("p = %v, se esperaba %v", p, uno[0])
		}
	})

	t.Run("ninguno expuesto, con bandera", func(t *testing.T) {
		p, err := decidirPuertoContenedor(nil, 3000)
		if err != nil {
			t.Fatalf("error inesperado: %v", err)
		}
		if p.numero != 3000 || p.protocolo != "tcp" {
			t.Errorf("p = %v, se esperaba 3000/tcp", p)
		}
	})

	t.Run("ninguno expuesto, sin bandera, pide --port", func(t *testing.T) {
		_, err := decidirPuertoContenedor(nil, 0)
		if err == nil {
			t.Fatal("se esperaba un error")
		}
		if !strings.Contains(err.Error(), "--port") {
			t.Errorf("error = %q, deberia pedir --port", err)
		}
	})

	t.Run("varios expuestos, sin bandera, pide --port sin adivinar", func(t *testing.T) {
		_, err := decidirPuertoContenedor(varios, 0)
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
		p, err := decidirPuertoContenedor(uno, 3000)
		if err != nil {
			t.Fatalf("error inesperado: %v", err)
		}
		if p.numero != 3000 {
			t.Errorf("p = %v, --port explicito deberia ganar", p)
		}
	})

	t.Run("la bandera gana a varios EXPOSE", func(t *testing.T) {
		p, err := decidirPuertoContenedor(varios, 9090)
		if err != nil {
			t.Fatalf("error inesperado: %v", err)
		}
		if p.numero != 9090 {
			t.Errorf("p = %v, --port explicito deberia ganar", p)
		}
	})

	t.Run("bandera fuera de rango", func(t *testing.T) {
		if _, err := decidirPuertoContenedor(uno, 70000); err == nil {
			t.Fatal("se esperaba un error por puerto fuera de rango")
		}
	})
}

// --- MH-13: eleccion de puerto libre ------------------------------------

func TestPuertoLibre(t *testing.T) {
	puerto, err := puertoLibre()
	if err != nil {
		t.Fatalf("puertoLibre() dio error: %v", err)
	}
	if !puertoValido(puerto) {
		t.Fatalf("puertoLibre() = %d, fuera de rango", puerto)
	}

	// Lo ha soltado: se puede volver a escuchar en el mismo puerto.
	l, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", puerto))
	if err != nil {
		t.Fatalf("el puerto %d no quedo libre: %v", puerto, err)
	}
	l.Close()
}

func TestPuertoLibreSoloLoopback(t *testing.T) {
	// El puerto se pide en 127.0.0.1, no en todas las interfaces.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("no se pudo escuchar en loopback: %v", err)
	}
	defer l.Close()

	dir, ok := l.Addr().(*net.TCPAddr)
	if !ok {
		t.Fatalf("direccion inesperada: %v", l.Addr())
	}
	if !dir.IP.IsLoopback() {
		t.Errorf("IP = %v, se esperaba loopback", dir.IP)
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

	otros := []string{
		"docker: no such image",
		"Cannot connect to the Docker daemon",
		"",
	}
	for _, texto := range otros {
		if esPuertoOcupado(errors.New(texto)) {
			t.Errorf("esPuertoOcupado(%q) = true, se esperaba false", texto)
		}
	}
	if esPuertoOcupado(nil) {
		t.Error("esPuertoOcupado(nil) = true, se esperaba false")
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
