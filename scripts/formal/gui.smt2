; Duration is signed int64 nanoseconds. Inputs are unrestricted unless noted.
(declare-const frame (_ BitVec 64))
(declare-const delay (_ BitVec 64))
(declare-const focus Bool)
(declare-const visible Bool)
(declare-const busy Bool)
(declare-const closing Bool)
(define-fun zero () (_ BitVec 64) (_ bv0 64))
(define-fun fast () (_ BitVec 64) (_ bv4166666 64))
(define-fun sixty () (_ BitVec 64) (_ bv16666666 64))
(define-fun slow () (_ BitVec 64) (_ bv100000000 64))
(define-fun oneSec () (_ BitVec 64) (_ bv1000000000 64))
(define-fun blinkOn () (_ BitVec 64) (_ bv600000000 64))

; 1. publicationPeriod: clamped to [240Hz, 10Hz] across all int64 inputs.
(push 1)
(assert (bvslt frame fast))
(check-sat) ; fast-clamp branch reachable
(pop 1)
(push 1)
(assert (and (bvsge frame fast) (bvsle frame slow)))
(check-sat) ; interior branch reachable
(pop 1)
(push 1)
(assert (bvsgt frame slow))
(check-sat) ; slow-clamp branch reachable
(pop 1)
(push 1)
(assert (distinct (publicationPeriod frame)
  (ite (bvslt frame fast) fast (ite (bvsgt frame slow) slow frame))))
(check-sat)
(pop 1)

; 2. echoWaitAllowed: focused && visible && !busy && !closing.
(push 1)
(assert (echoWaitAllowed focus visible busy closing))
(check-sat) ; allowed branch reachable
(pop 1)
(push 1)
(assert (not (echoWaitAllowed focus visible busy closing)))
(check-sat) ; disallowed branch reachable
(pop 1)
(push 1)
(assert (= (echoWaitAllowed focus visible busy closing)
           (or closing busy (not focus) (not visible))))
(check-sat)
(pop 1)

; 3. echoWaitBudget: feasible iff measured and inside frame allowance + 600us.
; Within that region the budget is min(cap, 2*delay) > 0, with no int64 wrap.
(define-fun cap () (_ BitVec 64)
  (bvsub (bvsdiv frame (_ bv6 64)) (_ bv200000 64)))
(define-fun feasible () Bool
  (and (bvsgt cap zero) (bvsgt delay zero)
       (bvsle delay (bvadd cap (_ bv600000 64)))))
(define-fun waitTime () (_ BitVec 64) (echoWaitBudget frame delay))
(define-fun twice () (_ BitVec 64) (bvadd delay delay))
(push 1)
(assert (and (= frame sixty) feasible (= waitTime cap)))
(check-sat) ; 60Hz cap-limited branch reachable
(pop 1)
(push 1)
(assert (and (= frame sixty) feasible (= waitTime twice)))
(check-sat) ; 60Hz latency-limited branch reachable
(pop 1)
(push 1)
(assert (not feasible))
(check-sat) ; infeasible branch reachable
(pop 1)
(push 1)
(assert (not (ite feasible
   (and (bvsgt waitTime zero) (bvsle waitTime cap) (bvsle waitTime twice)
        (or (= waitTime cap) (= waitTime twice)))
   (= waitTime zero))))
(check-sat)
(pop 1)

; 4. selectionAutoScrollDirection: all binary32 positions (incl. NaN/Inf) and
; 64-bit Go int heights. For overlapping margins the upper edge has priority.
(declare-const y (_ FloatingPoint 8 24))
(declare-const height (_ BitVec 64))
(define-fun upper () Bool (fp.lt y ((_ to_fp 8 24) RNE 24.0)))
(define-fun lower () Bool
  (fp.gt y ((_ to_fp 8 24) RNE (bvsub height (_ bv24 64)))))
(define-fun scroll () (_ BitVec 64) (selectionAutoScrollDirection y height))
(push 1)
(assert (and (bvsgt height zero) upper))
(check-sat) ; scroll-up branch reachable
(pop 1)
(push 1)
(assert (and (bvsgt height zero) (not upper) lower))
(check-sat) ; scroll-down branch reachable
(pop 1)
(push 1)
(assert (and (bvsgt height zero) (not upper) (not lower)))
(check-sat) ; neutral interior reachable
(pop 1)
(push 1)
(assert (bvsle height zero))
(check-sat) ; non-positive height reachable
(pop 1)
(push 1)
(assert (and (bvsgt height zero) (fp.isNaN y)))
(check-sat) ; NaN position reachable
(pop 1)
(push 1)
(assert (not (and
   (= (= scroll (bvneg (_ bv3 64))) (and (bvsgt height zero) upper))
   (= (= scroll (_ bv3 64)) (and (bvsgt height zero) (not upper) lower))
   (= (= scroll zero) (or (bvsle height zero) (not (or upper lower)))))))
(check-sat)
(pop 1)

; 5. nextRevealHold: all 64-bit int holds and visibility transitions.
(declare-const hold (_ BitVec 64))
(declare-const wasVisible Bool)
(define-fun nextHold () (_ BitVec 64) (nextRevealHold hold wasVisible visible))
(push 1)
(assert (not visible))
(check-sat) ; hidden branch reachable
(pop 1)
(push 1)
(assert (and visible (not wasVisible)))
(check-sat) ; reveal transition reachable
(pop 1)
(push 1)
(assert (and visible wasVisible (bvsgt hold zero)))
(check-sat) ; countdown branch reachable
(pop 1)
(push 1)
(assert (and visible wasVisible (bvsle hold zero)))
(check-sat) ; settled/clamped branch reachable
(pop 1)
(push 1)
(assert (not (ite (not visible) (= nextHold hold)
  (ite (not wasVisible) (= nextHold (_ bv8 64))
    (ite (bvsgt hold zero)
         (and (= nextHold (bvsub hold (_ bv1 64))) (bvsge nextHold zero) (bvslt nextHold hold))
         (= nextHold zero))))))
(check-sat)
(pop 1)

; 6. frameScheduleDelay: all 64-bit UnixNano timestamps (incl. negative/MinInt64)
; and arbitrary frame intervals (pending retries follow publicationPeriod).
(declare-const nowNano (_ BitVec 64))
(declare-const pending Bool)
(declare-const blinking Bool)
(define-fun sched () (_ BitVec 64) (frameScheduleDelay nowNano pending blinking frame))
(define-fun phase () (_ BitVec 64) (bvsrem nowNano oneSec))
(push 1)
(assert pending)
(check-sat) ; pending branch reachable
(pop 1)
(push 1)
(assert (and (not pending) (not blinking)))
(check-sat) ; idle non-blinking branch reachable
(pop 1)
(push 1)
(assert (and (not pending) blinking (bvsge nowNano zero) (bvslt phase blinkOn)))
(check-sat) ; blinking on-phase branch reachable
(pop 1)
(push 1)
(assert (and (not pending) blinking (bvsge nowNano zero) (bvsge phase blinkOn)))
(check-sat) ; blinking off-phase branch reachable
(pop 1)
(push 1)
(assert (and (not pending) blinking (bvslt nowNano zero)))
(check-sat) ; negative timestamp branch reachable
(pop 1)
(push 1)
(assert (not (and
  (bvsgt sched zero)
  (bvsle sched oneSec)
  (=> pending (= sched (publicationPeriod frame)))
  (=> (and (not pending) (not blinking)) (= sched oneSec))
  (=> (and (not pending) blinking (bvsge nowNano zero) (bvslt phase blinkOn))
      (and (= sched (bvsub blinkOn phase)) (bvsle sched blinkOn)))
  (=> (and (not pending) blinking (bvsge nowNano zero) (bvsge phase blinkOn))
      (and (= sched (bvsub oneSec phase)) (bvsle sched (_ bv400000000 64)))))))
(check-sat)
(pop 1)

; 7. tokenBucket.take ceiling-interval rate bound: tight 240/s bound in <= 1s.
(declare-const grants (_ BitVec 64))
(declare-const span (_ BitVec 64))
(push 1)
(assert (and (= grants (_ bv240 64))
             (bvsge span (bvmul (bvsub grants (_ bv1 64)) echoBypassInterval))
             (bvsle span oneSec)))
(check-sat) ; 240 grants within 1s reachable
(pop 1)
(push 1)
(assert (not (and
  (bvsgt echoBypassInterval zero)
  (bvsge (bvmul (_ bv240 64) echoBypassInterval) oneSec)
  (bvslt (bvmul (_ bv239 64) echoBypassInterval) oneSec)
  (=> (and (bvsge grants (_ bv1 64)) (bvsle grants (_ bv1000000 64))
           (bvsge span (bvmul (bvsub grants (_ bv1 64)) echoBypassInterval))
           (bvsle span oneSec))
      (bvsle grants (_ bv240 64))))))
(check-sat)
(pop 1)

; 8. settingsScrollClamp: IEEE-754 float64 bounds, boundary behavior, NaN
; propagation, and idempotence for all non-negative 64-bit content/viewport.
(declare-const offset (_ FloatingPoint 11 53))
(declare-const content (_ BitVec 64))
(declare-const viewport (_ BitVec 64))
(define-fun fZero () (_ FloatingPoint 11 53) ((_ to_fp 11 53) RNE (_ bv0 64)))
(define-fun scrollLim () (_ FloatingPoint 11 53) (settingsScrollLimit content viewport))
(define-fun clamped () (_ FloatingPoint 11 53) (settingsScrollClamp offset content viewport))
(define-fun clamped2 () (_ FloatingPoint 11 53) (settingsScrollClamp clamped content viewport))
(push 1)
(assert (and (bvsge content zero) (bvsge viewport zero) (bvsgt content viewport) (fp.lt offset fZero)))
(check-sat) ; negative offset clamp reachable
(pop 1)
(push 1)
(assert (and (bvsge content zero) (bvsge viewport zero) (bvsgt content viewport) (fp.gt offset scrollLim)))
(check-sat) ; overflow offset clamp reachable
(pop 1)
(push 1)
(assert (and (bvsge content zero) (bvsge viewport zero) (bvsgt content viewport) (fp.geq offset fZero) (fp.leq offset scrollLim)))
(check-sat) ; interior offset reachable
(pop 1)
(push 1)
(assert (and (bvsge content zero) (bvsge viewport zero) (fp.isNaN offset)))
(check-sat) ; NaN offset reachable
(pop 1)
(push 1)
(assert (and (bvsge content zero) (bvsge viewport zero)))
(assert (not (and
  (not (fp.isNaN scrollLim))
  (fp.geq scrollLim fZero)
  (=> (bvsle content viewport) (fp.eq scrollLim fZero))
  (=> (fp.isNaN offset) (fp.isNaN clamped))
  (=> (not (fp.isNaN offset))
      (and (not (fp.isNaN clamped))
           (fp.geq clamped fZero)
           (fp.leq clamped scrollLim)
           (=> (fp.leq offset fZero) (fp.eq clamped fZero))
           (=> (fp.geq offset scrollLim) (fp.eq clamped scrollLim))
           (=> (and (fp.geq offset fZero) (fp.leq offset scrollLim)) (fp.eq clamped offset))
           (fp.eq clamped2 clamped))))))
(check-sat)
(pop 1)
