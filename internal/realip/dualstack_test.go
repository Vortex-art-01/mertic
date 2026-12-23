package realip_test

import (
	"context"
	"encoding/binary"
	"io"
	"net"
	"testing"

	"golang.org/x/net/dns/dnsmessage"
)

// dualStackName — имя с адресами обоих семейств: ::1 и 127.0.0.1. localhost
// его не заменит: в Ubuntu, например, он записан в /etc/hosts только как
// 127.0.0.1.
const dualStackName = "dualstack.test"

// resolveDualStackName до конца теста подменяет резолвер по умолчанию таким, в
// котором есть dualStackName. Им пользуются и HTTP-, и gRPC-клиент агента,
// поэтому сами клиенты в тесте — настоящие, без особых настроек.
func resolveDualStackName(t *testing.T) {
	t.Helper()

	system := net.DefaultResolver
	t.Cleanup(func() { net.DefaultResolver = system })

	net.DefaultResolver = &net.Resolver{
		PreferGo: true, // системный резолвер Dial не вызывает
		Dial: func(context.Context, string, string) (net.Conn, error) {
			client, server := net.Pipe()
			go answerDNS(server)

			return client, nil
		},
	}
}

// answerDNS отвечает на один запрос DNS: у любого имени есть адреса ::1 и
// 127.0.0.1, а других записей нет.
func answerDNS(conn net.Conn) {
	defer conn.Close()

	// По потоковому соединению сообщение DNS идёт с длиной впереди.
	var size uint16
	if err := binary.Read(conn, binary.BigEndian, &size); err != nil {
		return
	}

	query := make([]byte, size)
	if _, err := io.ReadFull(conn, query); err != nil {
		return
	}

	var msg dnsmessage.Message
	if err := msg.Unpack(query); err != nil {
		return
	}

	msg.Response, msg.Authoritative = true, true

	for _, q := range msg.Questions {
		answer := dnsmessage.Resource{Header: dnsmessage.ResourceHeader{Name: q.Name, Class: q.Class}}

		switch q.Type {
		case dnsmessage.TypeA:
			answer.Body = &dnsmessage.AResource{A: [4]byte{127, 0, 0, 1}}
		case dnsmessage.TypeAAAA:
			answer.Body = &dnsmessage.AAAAResource{AAAA: [16]byte{15: 1}}
		default:
			continue
		}

		msg.Answers = append(msg.Answers, answer)
	}

	reply, err := msg.AppendPack(make([]byte, 2))
	if err != nil {
		return
	}
	binary.BigEndian.PutUint16(reply, uint16(len(reply)-2))

	_, _ = conn.Write(reply)
}
