package main

import "github.com/ti-mo/conntrack"

func connections(peers map[string]*PeerInfo) error {
	c, e := conntrack.Dial(nil)
	if e != nil {
		return e
	}
	defer c.Close()
	flows, e := c.Dump(nil)
	if e != nil {
		return e
	}
	for _, f := range flows {
		t := f.TupleOrig
		if p := peers[t.IP.SourceAddress.String()]; p != nil {
			switch t.Proto.Protocol {
			case 6:
				p.TCP++
			case 17:
				p.UDP++
			}
		}
	}
	return nil
}
