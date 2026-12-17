package h264sc

import (
	"errors"
	"fmt"
)

// Limits from the standard (7.4.2.1, 7.4.2.2, 7.4.3; level 6.2's MaxFS for
// the picture size). Values read as Exp-Golomb codes are used as sizes and
// loop counts, so a damaged parameter set must not get past these.
const (
	maxFrameMbs   = 139264
	maxRefIdx     = 32
	maxPocCycle   = 255
	maxLog2Extra  = 12 // log2_max_frame_num_minus4, log2_max_pic_order_cnt_lsb_minus4
	maxParamSetID = 31
)

var errParams = errors.New("h264sc: parameter set out of range")

type sps struct {
	id                      int
	chromaFormatIdc         int
	bitDepthLuma            int
	bitDepthChroma          int
	log2MaxFrameNum         int
	pocType                 int
	log2MaxPocLsb           int
	deltaPicOrderAlwaysZero bool
	frameMbsOnly            bool
	direct8x8Inference      bool
	widthMbs, heightMbs     int
	separateColourPlane     bool
}

type pps struct {
	id, spsID               int
	cabac                   bool
	bottomFieldPicOrder     bool
	numSliceGroups          int
	numRefIdxDefault        [2]int
	weightedPred            bool
	weightedBipredIdc       int
	picInitQP               int
	deblockingFilterControl bool
	constrainedIntraPred    bool
	redundantPicCntPresent  bool
	transform8x8Mode        bool
}

func skipScalingList(r *bitReader, size int) {
	last, next := 8, 8
	for j := 0; j < size; j++ {
		if next != 0 {
			delta := int(r.se())
			next = (last + delta + 256) % 256
		}
		if next != 0 {
			last = next
		}
	}
}

func parseSPS(rbsp []byte) (*sps, error) {
	r := &bitReader{b: rbsp, pos: 8}
	s := &sps{chromaFormatIdc: 1, bitDepthLuma: 8, bitDepthChroma: 8}
	profile := int(r.u(8))
	r.u(16) // constraint flags, level_idc
	s.id = int(r.ue())
	if s.id > maxParamSetID {
		return nil, errParams
	}
	switch profile {
	case 100, 110, 122, 244, 44, 83, 86, 118, 128, 138, 139, 134, 135:
		s.chromaFormatIdc = int(r.ue())
		if s.chromaFormatIdc > 3 {
			return nil, errParams
		}
		if s.chromaFormatIdc == 3 {
			s.separateColourPlane = r.flag()
		}
		s.bitDepthLuma = int(r.ue()) + 8
		s.bitDepthChroma = int(r.ue()) + 8
		if s.bitDepthLuma > 14 || s.bitDepthChroma > 14 {
			return nil, errParams
		}
		r.flag() // qpprime_y_zero_transform_bypass_flag
		if r.flag() {
			n := 8
			if s.chromaFormatIdc == 3 {
				n = 12
			}
			for i := 0; i < n; i++ {
				if r.flag() {
					if i < 6 {
						skipScalingList(r, 16)
					} else {
						skipScalingList(r, 64)
					}
				}
			}
		}
	}
	v := r.ue()
	if v > maxLog2Extra {
		return nil, errParams
	}
	s.log2MaxFrameNum = int(v) + 4
	s.pocType = int(r.ue())
	switch s.pocType {
	case 0:
		if v = r.ue(); v > maxLog2Extra {
			return nil, errParams
		}
		s.log2MaxPocLsb = int(v) + 4
	case 1:
		s.deltaPicOrderAlwaysZero = r.flag()
		r.se()
		r.se()
		n := r.ue()
		if n > maxPocCycle {
			return nil, errParams
		}
		for i := uint32(0); i < n && r.err == nil; i++ {
			r.se()
		}
	case 2:
	default:
		return nil, errParams
	}
	r.ue() // max_num_ref_frames
	r.flag()
	w, mu := r.ue(), r.ue()
	if w >= maxFrameMbs || mu >= maxFrameMbs {
		return nil, errParams
	}
	s.widthMbs = int(w) + 1
	mapUnits := int(mu) + 1
	s.frameMbsOnly = r.flag()
	if !s.frameMbsOnly {
		r.flag() // mb_adaptive_frame_field_flag
	}
	s.heightMbs = mapUnits
	if !s.frameMbsOnly {
		s.heightMbs *= 2
	}
	s.direct8x8Inference = r.flag()
	if s.widthMbs*s.heightMbs > maxFrameMbs {
		return nil, errParams
	}
	return s, r.err
}

func parsePPS(rbsp []byte, spss map[int]*sps) (*pps, error) {
	r := &bitReader{b: rbsp, pos: 8}
	p := &pps{}
	id, spsID := r.ue(), r.ue()
	if id > 255 || spsID > maxParamSetID {
		return nil, errParams
	}
	p.id, p.spsID = int(id), int(spsID)
	if spss[p.spsID] == nil {
		return nil, fmt.Errorf("h264sc: PPS %d refers to unknown SPS %d", p.id, p.spsID)
	}
	p.cabac = r.flag()
	p.bottomFieldPicOrder = r.flag()
	p.numSliceGroups = int(r.ue()) + 1
	if p.numSliceGroups > 1 {
		return nil, errors.New("h264sc: slice groups are not supported")
	}
	for l := 0; l < 2; l++ {
		n := r.ue()
		if n >= maxRefIdx {
			return nil, errParams
		}
		p.numRefIdxDefault[l] = int(n) + 1
	}
	p.weightedPred = r.flag()
	p.weightedBipredIdc = int(r.u(2))
	p.picInitQP = 26 + int(r.se())
	r.se() // pic_init_qs
	r.se() // chroma_qp_index_offset
	p.deblockingFilterControl = r.flag()
	p.constrainedIntraPred = r.flag()
	p.redundantPicCntPresent = r.flag()
	if r.moreRBSPData() {
		p.transform8x8Mode = r.flag()
		// pic scaling matrices and second_chroma_qp_index_offset don't
		// matter for the slice data syntax
	}
	return p, r.err
}

const (
	sliceP = 0
	sliceB = 1
	sliceI = 2
)

type sliceHeader struct {
	firstMb    int
	sliceType  int // sliceP, sliceB, sliceI
	pps        *pps
	sps        *sps
	numRefIdx  [2]int
	qp         int
	cabacInit  int
	headerBits int // in the RBSP, from its start (NAL header byte included)
}

func parseSliceHeader(rbsp []byte, nalType, nalRefIdc int, spss map[int]*sps, ppss map[int]*pps) (*sliceHeader, error) {
	r := &bitReader{b: rbsp, pos: 8}
	h := &sliceHeader{}
	h.firstMb = int(r.ue())
	st := int(r.ue()) % 5
	switch st {
	case 0:
		h.sliceType = sliceP
	case 1:
		h.sliceType = sliceB
	case 2:
		h.sliceType = sliceI
	default:
		return nil, errors.New("h264sc: SP/SI slices are not supported")
	}
	ppsID := int(r.ue())
	p := ppss[ppsID]
	if p == nil {
		return nil, fmt.Errorf("h264sc: slice refers to unknown PPS %d", ppsID)
	}
	s := spss[p.spsID]
	h.pps, h.sps = p, s
	if s.separateColourPlane {
		return nil, errors.New("h264sc: separate colour planes are not supported")
	}
	r.u(s.log2MaxFrameNum)
	field := false
	if !s.frameMbsOnly {
		field = r.flag()
		if field {
			r.flag()
		}
	}
	if !s.frameMbsOnly {
		return nil, errors.New("h264sc: interlaced streams are not supported")
	}
	if nalType == 5 {
		r.ue() // idr_pic_id
	}
	if s.pocType == 0 {
		r.u(s.log2MaxPocLsb)
		if p.bottomFieldPicOrder && !field {
			r.se()
		}
	}
	if s.pocType == 1 && !s.deltaPicOrderAlwaysZero {
		r.se()
		if p.bottomFieldPicOrder && !field {
			r.se()
		}
	}
	if p.redundantPicCntPresent {
		r.ue()
	}
	if h.sliceType == sliceB {
		r.flag() // direct_spatial_mv_pred_flag
	}
	h.numRefIdx = p.numRefIdxDefault
	if h.sliceType != sliceI {
		if r.flag() {
			for l := 0; l < 2; l++ {
				if l == 1 && h.sliceType != sliceB {
					break
				}
				n := r.ue()
				if n >= maxRefIdx {
					return nil, errParams
				}
				h.numRefIdx[l] = int(n) + 1
			}
		}
	}
	if h.sliceType != sliceB {
		h.numRefIdx[1] = 0
	}
	if h.sliceType == sliceI {
		h.numRefIdx[0] = 0
	}
	// ref_pic_list_modification
	for l := 0; l < 2; l++ {
		if (l == 0 && h.sliceType != sliceI) || (l == 1 && h.sliceType == sliceB) {
			if r.flag() {
				for {
					idc := r.ue()
					if idc == 3 || r.err != nil {
						break
					}
					r.ue()
				}
			}
		}
	}
	if (p.weightedPred && h.sliceType == sliceP) || (p.weightedBipredIdc == 1 && h.sliceType == sliceB) {
		r.ue() // luma_log2_weight_denom
		chroma := s.chromaFormatIdc != 0
		if chroma {
			r.ue()
		}
		for l := 0; l < 2; l++ {
			if l == 1 && h.sliceType != sliceB {
				break
			}
			for i := 0; i < h.numRefIdx[l]; i++ {
				if r.flag() {
					r.se()
					r.se()
				}
				if chroma && r.flag() {
					for j := 0; j < 4; j++ {
						r.se()
					}
				}
			}
		}
	}
	if nalRefIdc != 0 {
		if nalType == 5 {
			r.flag()
			r.flag()
		} else if r.flag() {
			for {
				op := r.ue()
				if op == 0 || r.err != nil {
					break
				}
				if op == 1 || op == 3 {
					r.ue()
				}
				if op == 2 {
					r.ue()
				}
				if op == 3 || op == 6 {
					r.ue()
				}
				if op == 4 {
					r.ue()
				}
			}
		}
	}
	if p.cabac && h.sliceType != sliceI {
		h.cabacInit = int(r.ue())
		if h.cabacInit > 2 {
			return nil, errors.New("h264sc: invalid cabac_init_idc")
		}
	}
	h.qp = p.picInitQP + int(r.se())
	if p.deblockingFilterControl {
		if r.ue() != 1 {
			r.se()
			r.se()
		}
	}
	h.headerBits = r.pos
	return h, r.err
}
