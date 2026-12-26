/-!
  specs/lean/ZModemWire.lean — Standalone Lean 4 formal falsification & soundness spec (L0):
  Pure stdlib unbounded semantic, algebraic, and fixed-width safety proofs for
  `core/internal/usecase/zmodem/internal/zproto`:
    1. ZDLE encode/decode bijection in normal & ESCCTL modes (with pre-fix `@`-after-`CR`
       falsification witness vs GNU lrzsz 0.12.20 `CR`-after-`@`).
    2. 5xCAN non-interference (`zdleEncode` never emits 2 or 5 consecutive `0x18` bytes;
       witness showing raw unescaped `0x18 x 5` triggers abort).
    3. ZHEX framing round-trip, GNU lrzsz 0.12.20 CRC-16 golden vectors & bit-flip rejection.
    4. Fixed-width `Int64`/`UInt32` 4 GiB offset/resume & `ZEOF` no-wraparound safety.
  Verify with: `lean specs/lean/ZModemWire.lean`
-/

namespace XOps.ZModemWire

/-! ### 0. Constants, Sublist Predicate & Depth-8 Exhaustive Byte Checker -/
def bZPAD  : UInt8 := 0x2a
def bZDLE  : UInt8 := 0x18
def bZHEX  : UInt8 := 0x42
def bCR    : UInt8 := 0x0d
def bLF    : UInt8 := 0x0a
def bAT    : UInt8 := 0x40
def bZRUB0 : UInt8 := 0x6c
def bZRUB1 : UInt8 := 0x6d
def ContainsSublist (needle hay : List UInt8) : Prop := ∃ pre suf, hay = pre ++ needle ++ suf
def twoCAN  : List UInt8 := [bZDLE, bZDLE]
def fiveCAN : List UInt8 := [bZDLE, bZDLE, bZDLE, bZDLE, bZDLE]

/-- Balanced binary checker over `[lo, lo + 2^d)` (depth 8 for all 256 `UInt8` values). -/
def checkPow2 (p : Nat → Bool) : Nat → Nat → Bool
  | 0, lo => p lo
  | d + 1, lo => checkPow2 p d lo && checkPow2 p d (lo + 2 ^ d)

private theorem checkPow2_sound (p : Nat → Bool) :
    ∀ d lo n, checkPow2 p d lo = true → lo ≤ n → n < lo + 2 ^ d → p n = true := by
  intro d; induction d with
  | zero =>
    intro lo n h hlo hhi
    have heq : n = lo := by omega
    rw [heq]; exact h
  | succ d ih =>
    intro lo n h hlo hhi; simp only [checkPow2, Bool.and_eq_true] at h
    have : 2 ^ (d + 1) = 2 ^ d + 2 ^ d := by omega
    by_cases hmid : n < lo + 2 ^ d
    · exact ih lo n h.1 hlo hmid
    · exact ih (lo + 2 ^ d) n h.2 (by omega) (by omega)

private theorem forAllUInt8 (p : UInt8 → Bool)
    (h : checkPow2 (fun n => p (UInt8.ofNat n)) 8 0 = true) (b : UInt8) : p b = true := by
  have hb := checkPow2_sound (fun n => p (UInt8.ofNat n)) 8 0 b.toNat h (Nat.zero_le _) (by have := b.toNat_lt; omega)
  simpa [UInt8.ofNat_toNat] using hb

/-! ### 1. ZDLE Encode/Decode Bijection & `@`-after-`CR` Falsification (`zdle.go`) -/
def zdleNeedsEscape (escCtl prevAt : Bool) (b : UInt8) : Bool :=
  b == 0x18 || b == 0x10 || b == 0x90 || b == 0x11 || b == 0x91 || b == 0x13 || b == 0x93 ||
  ((b == 0x0d || b == 0x8d) && (escCtl || prevAt)) ||
  ((b == 0x7f || b == 0xff) && escCtl) || (escCtl && (b &&& 0x60) == 0)

def zdleEscapeByte (b : UInt8) : UInt8 :=
  if b == 0x7f then bZRUB0 else if b == 0xff then bZRUB1 else b ^^^ 0x40

def zdleEncodeStep (escCtl prevAt : Bool) (b : UInt8) : List UInt8 × Bool :=
  if !zdleNeedsEscape escCtl prevAt b then ([b], (b &&& 0x7f) == bAT)
  else let esc := zdleEscapeByte b; ([bZDLE, esc], (esc &&& 0x7f) == bAT)

def zdleEncodeAux (escCtl : Bool) : Bool → List UInt8 → List UInt8
  | _, [] => []
  | prevAt, b :: rest =>
    let (out, nextAt) := zdleEncodeStep escCtl prevAt b
    out ++ zdleEncodeAux escCtl nextAt rest

def zdleEncode (escCtl : Bool) (bs : List UInt8) : List UInt8 := zdleEncodeAux escCtl false bs

/-- Pre-fix buggy encoder: escapes `@` (`0x40`/`0xc0`) after `CR` (`0x0d`/`0x8d`),
    emitting `[0x18, 0x00]` which violates lrzsz `zdlread`'s `(c & 0x60) == 0x40`. -/
def preFixEncodeAtAfterCRAux : Bool → List UInt8 → List UInt8
  | _, [] => []
  | prevCR, b :: rest =>
    if (b == 0x40 || b == 0xc0) && prevCR then
      [bZDLE, b ^^^ 0x40] ++ preFixEncodeAtAfterCRAux false rest
    else
      let (out, _) := zdleEncodeStep false false b
      out ++ preFixEncodeAtAfterCRAux ((out.getLastD 0 &&& 0x7f) == bCR) rest

def preFixEncodeAtAfterCR (bs : List UInt8) : List UInt8 := preFixEncodeAtAfterCRAux false bs

inductive ZDLEDecodeResult where
  | ok (data : List UInt8) | aborted | err
  deriving DecidableEq, Repr

def isIgnoredFlowCtrl (b : UInt8) : Bool := b == 0x11 || b == 0x13 || b == 0x91 || b == 0x93
def isIgnoredRawCtrl (escCtl : Bool) (b : UInt8) : Bool :=
  isIgnoredFlowCtrl b || (escCtl && b != bZDLE && (b &&& 0x60) == 0)
def decodeZDLEEscaped (c : UInt8) : Option UInt8 :=
  if c == bZRUB0 then some 0x7f else if c == bZRUB1 then some 0xff
  else if (c &&& 0x60) == 0x40 then some (c ^^^ 0x40) else none

/-- Faithful model of GNU lrzsz `zdlread` + `zproto/zdle.go` (`ZDLEDecode`). -/
def zdleDecodeAfterCAN (escCtl : Bool) (canCount : Nat) (acc : List UInt8) : List UInt8 → ZDLEDecodeResult
  | [] => .err
  | c :: rest =>
    if c == bZDLE then
      if canCount + 1 ≥ 5 then .aborted else zdleDecodeAfterCAN escCtl (canCount + 1) acc rest
    else if isIgnoredFlowCtrl c then zdleDecodeAfterCAN escCtl canCount acc rest
    else if canCount > 1 then .err
    else match decodeZDLEEscaped c with
      | none => .err | some v => zdleDecodeLoop escCtl (v :: acc) rest
where
  zdleDecodeLoop (escCtl : Bool) (acc : List UInt8) : List UInt8 → ZDLEDecodeResult
  | [] => .ok acc.reverse
  | b :: rest =>
    if isIgnoredRawCtrl escCtl b then zdleDecodeLoop escCtl acc rest
    else if b == bZDLE then zdleDecodeAfterCAN escCtl 1 acc rest
    else zdleDecodeLoop escCtl (b :: acc) rest

def zdleDecode (escCtl : Bool) (wire : List UInt8) : ZDLEDecodeResult :=
  zdleDecodeAfterCAN.zdleDecodeLoop escCtl [] wire

theorem counterexample_prefix_at_after_cr_rejected :
    preFixEncodeAtAfterCR [0x0d, 0x40] = [0x0d, 0x18, 0x00] ∧
    zdleDecode false (preFixEncodeAtAfterCR [0x0d, 0x40]) = .err ∧
    zdleEncode false [0x40, 0x0d] = [0x40, 0x18, 0x4d] ∧
    zdleDecode false (zdleEncode false [0x40, 0x0d]) = .ok [0x40, 0x0d] ∧
    zdleDecode false (zdleEncode false [0x0d, 0x40]) = .ok [0x0d, 0x40] := by decide

private def checkByteStep (escCtl prevAt : Bool) (b : UInt8) : Bool :=
  if !zdleNeedsEscape escCtl prevAt b then !isIgnoredRawCtrl escCtl b && b != bZDLE
  else let esc := zdleEscapeByte b; esc != bZDLE && !isIgnoredFlowCtrl esc && decodeZDLEEscaped esc == some b

private theorem zdleStep_props (escCtl prevAt : Bool) (b : UInt8) : checkByteStep escCtl prevAt b = true := by
  have hall : ∀ x : UInt8, (checkByteStep false false x && checkByteStep false true x &&
      checkByteStep true false x && checkByteStep true true x) = true := forAllUInt8 _ (by decide)
  have h := hall b; cases escCtl <;> cases prevAt <;> simp_all

private theorem zdleDecodeLoop_encodeAux (escCtl prevAt : Bool) (acc bs : List UInt8) :
    zdleDecodeAfterCAN.zdleDecodeLoop escCtl acc (zdleEncodeAux escCtl prevAt bs) = .ok (acc.reverse ++ bs) := by
  induction bs generalizing prevAt acc with
  | nil => simp [zdleEncodeAux, zdleDecodeAfterCAN.zdleDecodeLoop]
  | cons b rest ih =>
    have hp := zdleStep_props escCtl prevAt b; unfold checkByteStep at hp
    simp only [zdleEncodeAux, zdleEncodeStep]
    cases hneed : zdleNeedsEscape escCtl prevAt b with
    | false =>
      simp only [hneed, Bool.not_false, ↓reduceIte, Bool.and_eq_true, Bool.not_eq_true', bne_iff_ne] at hp ⊢
      simp only [List.singleton_append, zdleDecodeAfterCAN.zdleDecodeLoop, hp.1,
        Bool.false_eq_true, ↓reduceIte, show (b == bZDLE) = false from beq_false_of_ne hp.2]
      rw [ih]; simp [List.append_assoc]
    | true =>
      simp only [hneed, Bool.not_true, Bool.false_eq_true, ↓reduceIte, Bool.and_eq_true,
        Bool.not_eq_true', bne_iff_ne, beq_iff_eq] at hp ⊢
      have hign : isIgnoredRawCtrl escCtl bZDLE = false := by cases escCtl <;> decide
      simp only [List.cons_append, List.nil_append, zdleDecodeAfterCAN.zdleDecodeLoop, hign,
        beq_self_eq_true, Bool.false_eq_true, ↓reduceIte, zdleDecodeAfterCAN,
        show (zdleEscapeByte b == bZDLE) = false from beq_false_of_ne hp.1.1, hp.1.2, hp.2]
      rw [ih]; simp [List.append_assoc]

/-- Universal ZDLE encode/decode bijection in both normal and ESCCTL modes. -/
theorem zdle_roundtrip (escCtl : Bool) (bs : List UInt8) :
    zdleDecode escCtl (zdleEncode escCtl bs) = .ok bs := by
  simpa [zdleDecode, zdleEncode] using zdleDecodeLoop_encodeAux escCtl false [] bs

/-! ### 2. 5xCAN Non-Interference Safety Theorem -/
theorem counterexample_raw_five_can_aborts :
    ContainsSublist fiveCAN fiveCAN ∧
    zdleDecode false fiveCAN = .aborted ∧
    zdleDecode false (zdleEncode false fiveCAN) = .ok fiveCAN :=
  ⟨⟨[], [], rfl⟩, by decide, by decide⟩

def NoAdjCAN : Bool → List UInt8 → Prop
  | _, [] => True
  | true, x :: xs => x ≠ bZDLE ∧ NoAdjCAN false xs
  | false, x :: xs => NoAdjCAN (x == bZDLE) xs

private theorem noAdjCAN_encodeAux (escCtl prevAt : Bool) (bs : List UInt8) :
    NoAdjCAN false (zdleEncodeAux escCtl prevAt bs) := by
  induction bs generalizing prevAt with
  | nil => simp [zdleEncodeAux, NoAdjCAN]
  | cons b rest ih =>
    have hp := zdleStep_props escCtl prevAt b; unfold checkByteStep at hp
    simp only [zdleEncodeAux, zdleEncodeStep]
    cases hneed : zdleNeedsEscape escCtl prevAt b with
    | false =>
      simp only [hneed, Bool.not_false, ↓reduceIte, Bool.and_eq_true, Bool.not_eq_true', bne_iff_ne] at hp ⊢
      simp only [List.singleton_append, NoAdjCAN, show (b == bZDLE) = false from beq_false_of_ne hp.2]; exact ih _
    | true =>
      simp only [hneed, Bool.not_true, Bool.false_eq_true, ↓reduceIte, Bool.and_eq_true,
        Bool.not_eq_true', bne_iff_ne, beq_iff_eq] at hp ⊢
      simp only [List.cons_append, List.nil_append, NoAdjCAN, beq_self_eq_true]; exact ⟨hp.1.1, ih _⟩

private theorem noAdjCAN_not_contains_twoCAN :
    ∀ (prevIsCAN : Bool) (xs : List UInt8), NoAdjCAN prevIsCAN xs → ¬ ContainsSublist twoCAN xs := by
  intro prevIsCAN xs hno ⟨pre, suf, heq⟩
  induction pre generalizing prevIsCAN xs with
  | nil =>
    simp only [List.nil_append, twoCAN, List.cons_append] at heq; subst heq
    cases prevIsCAN with | true => exact hno.1 rfl | false => simp only [NoAdjCAN, beq_self_eq_true] at hno; exact hno.1 rfl
  | cons p ps ih =>
    simp only [List.cons_append] at heq; subst heq
    cases prevIsCAN with | true => exact ih false _ hno.2 rfl | false => exact ih (p == bZDLE) _ hno rfl

theorem zdle_never_emits_two_can (escCtl : Bool) (bs : List UInt8) :
    ¬ ContainsSublist twoCAN (zdleEncode escCtl bs) :=
  noAdjCAN_not_contains_twoCAN false _ (noAdjCAN_encodeAux escCtl false bs)

theorem zdle_never_emits_five_can (escCtl : Bool) (bs : List UInt8) :
    ¬ ContainsSublist fiveCAN (zdleEncode escCtl bs) := by
  rintro ⟨pre, suf, heq⟩; apply zdle_never_emits_two_can escCtl bs
  exact ⟨pre, [bZDLE, bZDLE, bZDLE] ++ suf, by simpa [twoCAN, fiveCAN, List.append_assoc] using heq⟩

/-! ### 3. ZHEX Header Framing Round-Trip & CRC-16 Integrity (`crc.go`, `frame.go`) -/
structure ZHeader where
  typ : UInt8
  d0 : UInt8
  d1 : UInt8
  d2 : UInt8
  d3 : UInt8
  deriving DecidableEq, Repr

def xorBits : Nat → Nat → Nat → Nat
  | 0, _, _ => 0
  | k + 1, a, b => (if (a % 2) != (b % 2) then 1 else 0) + 2 * xorBits k (a / 2) (b / 2)

def crc16Bit (c : Nat) : Nat :=
  let s := (c * 2) % 65536; if c ≥ 32768 then xorBits 16 s 0x1021 else s

def crc16Byte (crc : Nat) (b : UInt8) : Nat :=
  let c := xorBits 16 crc (b.toNat * 256)
  crc16Bit (crc16Bit (crc16Bit (crc16Bit (crc16Bit (crc16Bit (crc16Bit (crc16Bit c)))))))

def crc16 (bs : List UInt8) : UInt16 := UInt16.ofNat (bs.foldl crc16Byte 0)
def hexDigit (n : UInt8) : UInt8 := if n < 10 then 0x30 + n else 0x61 + (n - 10)
def decodeHexNibble (b : UInt8) : Option UInt8 :=
  if 0x30 ≤ b && b ≤ 0x39 then some (b - 0x30)
  else if 0x61 ≤ b && b ≤ 0x66 then some (b - 0x61 + 10)
  else if 0x41 ≤ b && b ≤ 0x46 then some (b - 0x41 + 10) else none

def decodeHexByte (hi lo : UInt8) : Option UInt8 :=
  match decodeHexNibble hi, decodeHexNibble lo with
  | some h, some l => some ((h <<< 4) ||| l) | _, _ => none

def encodeHexByte (b : UInt8) : List UInt8 := [hexDigit (b >>> 4), hexDigit (b &&& 0x0f)]
def encodeZHex (h : ZHeader) : List UInt8 :=
  let raw := [h.typ, h.d0, h.d1, h.d2, h.d3]; let c := crc16 raw
  [bZPAD, bZPAD, bZDLE, bZHEX] ++ (raw ++ [(c >>> 8).toUInt8, c.toUInt8]).flatMap encodeHexByte ++ [bCR, bLF]

def preFixDecodeZHexNoCRC : List UInt8 → Option ZHeader
  | b0 :: b1 :: b2 :: b3 :: h0 :: l0 :: h1 :: l1 :: h2 :: l2 :: h3 :: l3 :: h4 :: l4 :: _ :: _ :: _ :: _ :: _ =>
    if b0 == bZPAD && b1 == bZPAD && b2 == bZDLE && b3 == bZHEX then
      match decodeHexByte h0 l0, decodeHexByte h1 l1, decodeHexByte h2 l2,
            decodeHexByte h3 l3, decodeHexByte h4 l4 with
      | some t, some d0, some d1, some d2, some d3 => some ⟨t, d0, d1, d2, d3⟩ | _, _, _, _, _ => none
    else none
  | _ => none

def decodeZHex : List UInt8 → Option ZHeader
  | b0 :: b1 :: b2 :: b3 :: h0 :: l0 :: h1 :: l1 :: h2 :: l2 :: h3 :: l3 :: h4 :: l4 :: hc0 :: lc0 :: hc1 :: lc1 :: _ =>
    if b0 == bZPAD && b1 == bZPAD && b2 == bZDLE && b3 == bZHEX then
      match decodeHexByte h0 l0, decodeHexByte h1 l1, decodeHexByte h2 l2,
            decodeHexByte h3 l3, decodeHexByte h4 l4, decodeHexByte hc0 lc0, decodeHexByte hc1 lc1 with
      | some t, some d0, some d1, some d2, some d3, some ch, some cl =>
        if crc16 [t, d0, d1, d2, d3] == ((ch.toUInt16 <<< 8) ||| cl.toUInt16) then some ⟨t, d0, d1, d2, d3⟩ else none
      | _, _, _, _, _, _, _ => none
    else none
  | _ => none

theorem golden_lrzsz_crc16_vectors :
    crc16 [0x00, 0x00, 0x00, 0x00, 0x00] = 0x0000 ∧
    crc16 [0x01, 0x00, 0x00, 0x00, 0x23] = 0xbe50 ∧
    crc16 [0x08, 0x00, 0x00, 0x00, 0x00] = 0x022d ∧
    crc16 [0x31, 0x32, 0x33, 0x34, 0x35, 0x36, 0x37, 0x38, 0x39] = 0x31c3 := by
  refine ⟨by decide, by decide, by decide, ?_⟩
  have h1 : ([0x31, 0x32, 0x33, 0x34, 0x35] : List UInt8).foldl crc16Byte 0 = 0x546c := by decide
  have h2 : UInt16.ofNat (([0x36, 0x37, 0x38, 0x39] : List UInt8).foldl crc16Byte 0x546c) = 0x31c3 := by decide
  unfold crc16
  rw [show ([0x31, 0x32, 0x33, 0x34, 0x35, 0x36, 0x37, 0x38, 0x39] : List UInt8) =
    [0x31, 0x32, 0x33, 0x34, 0x35] ++ [0x36, 0x37, 0x38, 0x39] from rfl, List.foldl_append, h1]
  exact h2

theorem counterexample_bitflip_rejected_by_zhex :
    let wireZRInit : List UInt8 :=
      [0x2a, 0x2a, 0x18, 0x42, 0x30, 0x31, 0x30, 0x30, 0x30, 0x30, 0x30, 0x30, 0x32, 0x32,
       0x62, 0x65, 0x35, 0x30, 0x0d, 0x0a]
    preFixDecodeZHexNoCRC wireZRInit = some ⟨0x01, 0x00, 0x00, 0x00, 0x22⟩ ∧
    decodeZHex wireZRInit = none := ⟨by decide, by decide⟩

private theorem decodeHexByte_encodeHexByte (b : UInt8) :
    decodeHexByte (hexDigit (b >>> 4)) (hexDigit (b &&& 0x0f)) = some b := by
  have h : ∀ x : UInt8, (decodeHexByte (hexDigit (x >>> 4)) (hexDigit (x &&& 0x0f)) == some x) = true :=
    forAllUInt8 _ (by decide)
  exact beq_iff_eq.mp (h b)

private theorem uint16_split_recombine (c : UInt16) :
    (((c >>> 8).toUInt8).toUInt16 <<< 8) ||| (c.toUInt8).toUInt16 = c := by
  apply UInt16.toBitVec_inj.mp; apply BitVec.eq_of_getLsbD_eq; intro i hi
  have h8 : (UInt16.toBitVec 8 % 16) = 8#16 := by decide
  simp only [UInt16.toBitVec_or, UInt16.toBitVec_shiftLeft, UInt8.toBitVec_toUInt16,
    UInt16.toBitVec_toUInt8, UInt16.toBitVec_shiftRight, h8, BitVec.getLsbD_or, BitVec.getLsbD_setWidth]
  by_cases hlt : i < 8
  · simp [hlt, hi]
  · simp [hlt, hi, show i - 8 < 8 by omega, show 8 + (i - 8) = i by omega]

theorem zhex_roundtrip (h : ZHeader) : decodeZHex (encodeZHex h) = some h := by
  simp only [encodeZHex, encodeHexByte, List.flatMap_cons, List.flatMap_nil,
    List.cons_append, List.nil_append, decodeZHex, bZPAD, bZDLE, bZHEX, beq_self_eq_true,
    Bool.and_self, ↓reduceIte, decodeHexByte_encodeHexByte, uint16_split_recombine]

/-! ### 4. Fixed-Width `Int64`/`UInt32` 4 GiB Offset & `ZEOF` No-Wraparound Safety (`frame.go`) -/
def maxUint32Int64 : Int64 := 4294967295
def fourGiBInt64   : Int64 := 4294967296
def preFixCastOffset32 (off : Int64) : UInt32 := UInt32.ofNat off.toInt.toNat
def postFixValidateOffset32 (off : Int64) : Option UInt32 :=
  if off < 0 || off > maxUint32Int64 then none else some (UInt32.ofNat off.toInt.toNat)

def preFixVerifyEOF (received : Int64) (eofPos : UInt32) : Bool :=
  UInt32.ofNat received.toInt.toNat == eofPos
def postFixVerifyEOF (received : Int64) (metaSize : Option Int64) (eofPos : UInt32) : Bool :=
  if received < 0 then false
  else (match metaSize with | none => received ≤ maxUint32Int64 | some ms => received == ms) &&
       (UInt32.ofNat received.toInt.toNat == eofPos)

theorem counterexample_4gib_resume_wraps_to_zero :
    preFixCastOffset32 fourGiBInt64 = 0 ∧
    postFixValidateOffset32 fourGiBInt64 = none ∧ postFixValidateOffset32 (-1) = none := by decide

theorem counterexample_4gib_eof_silent_truncation :
    let fourGiBPlus100 : Int64 := 4294967396
    preFixVerifyEOF fourGiBPlus100 100 = true ∧
    postFixVerifyEOF 100 (some fourGiBPlus100) 100 = false ∧
    postFixVerifyEOF fourGiBPlus100 none 100 = false ∧
    postFixVerifyEOF fourGiBPlus100 (some fourGiBPlus100) 100 = true := by decide

private theorem int64_zero_toInt : (0 : Int64).toInt = 0 := by decide
private theorem maxUint32Int64_toInt : maxUint32Int64.toInt = 4294967295 := by decide
theorem validateOffset32_sound (off : Int64) (u : UInt32)
    (h : postFixValidateOffset32 off = some u) :
    0 ≤ off.toInt ∧ off.toInt ≤ 4294967295 ∧ (u.toNat : Int) = off.toInt := by
  have h0 := int64_zero_toInt; have hmax := maxUint32Int64_toInt
  unfold postFixValidateOffset32 at h; split at h
  · cases h
  · rename_i hnot; cases h
    simp only [Bool.or_eq_true, decide_eq_true_eq, not_or, gt_iff_lt, Int64.lt_iff_toInt_lt, h0, hmax] at hnot
    refine ⟨by omega, by omega, ?_⟩
    rw [UInt32.toNat_ofNat', Nat.mod_eq_of_lt (by omega : off.toInt.toNat < 2 ^ 32)]; omega

theorem validateOffset32_complete (off : Int64) (hlo : 0 ≤ off.toInt) (hhi : off.toInt ≤ 4294967295) :
    ∃ u, postFixValidateOffset32 off = some u ∧ (u.toNat : Int) = off.toInt := by
  have h0 := int64_zero_toInt; have hmax := maxUint32Int64_toInt
  have hnot : (off < 0 || off > maxUint32Int64) = false := by
    simp only [Bool.or_eq_false_iff, decide_eq_false_iff_not, gt_iff_lt, Int64.lt_iff_toInt_lt, h0, hmax]; omega
  refine ⟨UInt32.ofNat off.toInt.toNat, by unfold postFixValidateOffset32; simp [hnot], ?_⟩
  rw [UInt32.toNat_ofNat', Nat.mod_eq_of_lt (by omega : off.toInt.toNat < 2 ^ 32)]; omega

theorem validateOffset32_rejects_overflow (off : Int64) (hov : off.toInt > 4294967295) :
    postFixValidateOffset32 off = none := by
  have hmax := maxUint32Int64_toInt
  have hgt : maxUint32Int64 < off := by rw [Int64.lt_iff_toInt_lt]; omega
  unfold postFixValidateOffset32; simp [gt_iff_lt, hgt]

theorem verifyEOF_no_silent_wraparound (received : Int64) (metaSize : Option Int64) (eofPos : UInt32)
    (h : postFixVerifyEOF received metaSize eofPos = true) :
    0 ≤ received.toInt ∧
    (received.toInt ≤ 4294967295 → (eofPos.toNat : Int) = received.toInt) ∧
    (received.toInt > 4294967295 →
      metaSize = some received ∧ eofPos.toNat = received.toInt.toNat % 4294967296) := by
  have h0 := int64_zero_toInt; have hmax := maxUint32Int64_toInt
  unfold postFixVerifyEOF at h
  by_cases hneg : received < 0
  · simp [hneg] at h
  · simp only [hneg, ↓reduceIte, Bool.and_eq_true, beq_iff_eq] at h
    have hge : 0 ≤ received.toInt := by
      have : ¬(received.toInt < (0 : Int64).toInt) := by simpa [Int64.lt_iff_toInt_lt] using hneg
      omega
    have heof : eofPos.toNat = received.toInt.toNat % 4294967296 := by
      simpa [UInt32.toNat_ofNat'] using (congrArg UInt32.toNat h.2).symm
    refine ⟨hge, fun hle => by rw [heof, Nat.mod_eq_of_lt (by omega)]; omega, fun hgt => ?_⟩
    cases metaSize with
    | none => have := Int64.le_iff_toInt_le.mp (by simpa using h.1); omega
    | some ms => exact ⟨congrArg some (by simpa using h.1 : received = ms).symm, heof⟩

end XOps.ZModemWire

/-! ### 5. Axiom Cleanliness Audit -/
#print axioms XOps.ZModemWire.counterexample_prefix_at_after_cr_rejected
#print axioms XOps.ZModemWire.zdle_roundtrip
#print axioms XOps.ZModemWire.counterexample_raw_five_can_aborts
#print axioms XOps.ZModemWire.zdle_never_emits_two_can
#print axioms XOps.ZModemWire.zdle_never_emits_five_can
#print axioms XOps.ZModemWire.golden_lrzsz_crc16_vectors
#print axioms XOps.ZModemWire.counterexample_bitflip_rejected_by_zhex
#print axioms XOps.ZModemWire.zhex_roundtrip
#print axioms XOps.ZModemWire.counterexample_4gib_resume_wraps_to_zero
#print axioms XOps.ZModemWire.counterexample_4gib_eof_silent_truncation
#print axioms XOps.ZModemWire.validateOffset32_sound
#print axioms XOps.ZModemWire.validateOffset32_complete
#print axioms XOps.ZModemWire.validateOffset32_rejects_overflow
#print axioms XOps.ZModemWire.verifyEOF_no_silent_wraparound
