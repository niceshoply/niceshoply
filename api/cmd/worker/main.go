// package main 是 niceshoply-worker 的最小入口（M0 占位，M1 起接入 Outbox/Asynq 消费）。
package main

import "log"

func main() {
	log.Println("niceshoply-worker skeleton: no jobs registered yet")
}
