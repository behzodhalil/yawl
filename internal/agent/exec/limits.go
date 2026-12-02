package exec

import "fmt"

func checkCPU(service string, cpu float64, host int) string {
	if cpu > float64(host) {
		return fmt.Sprintf("%s asks for %g CPUs; this server has %d.", service, cpu, host)
	}
	return ""
}
