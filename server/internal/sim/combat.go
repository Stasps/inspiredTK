package sim

import "inspiredtk/server/internal/domain"

// BattleParams - целочисленные параметры боя из конфига (промилле).
type BattleParams struct {
	AttackStat              int64
	DefenseStat             int64
	DefenseModifierPerMille int64
	RaidThresholdPerMille   int64
	RaidFactorPerMille      int64
}

// BattleOutcome - результат боя: потери сторон и победа атакующего.
type BattleOutcome struct {
	AttackerLosses int
	DefenderLosses int
	AttackerWon    bool
}

// ResolvePowerBattle - детерминированный расчёт боя по готовым суммарным
// силам атаки и обороны (целочисленная арифметика с floor).
// Атака: проигравший теряет 100%, победитель - долю по соотношению сил.
// Набег: при перевесе сильнее порога - как атака; иначе обе стороны теряют
// пропорционально с фактором набега.
func ResolvePowerBattle(attackerCount, defenderCount int, atkPower, defPower int64, mode domain.MarchType, raidThresholdPerMille, raidFactorPerMille int64) BattleOutcome {
	if attackerCount <= 0 {
		return BattleOutcome{}
	}
	if defenderCount <= 0 {
		return BattleOutcome{AttackerWon: true}
	}
	if atkPower <= 0 {
		return BattleOutcome{AttackerWon: false, AttackerLosses: attackerCount, DefenderLosses: 0}
	}
	if defPower <= 0 {
		return BattleOutcome{AttackerWon: true, AttackerLosses: 0, DefenderLosses: defenderCount}
	}

	if atkPower > defPower {
		out := BattleOutcome{AttackerWon: true}
		if mode == domain.MarchRaid && !superior(atkPower, defPower, raidThresholdPerMille) {
			out.AttackerLosses = proportionalLosses(attackerCount, defPower, atkPower, raidFactorPerMille)
			out.DefenderLosses = proportionalLosses(defenderCount, atkPower, defPower, raidFactorPerMille)
			return out
		}
		out.DefenderLosses = defenderCount
		out.AttackerLosses = int(int64(attackerCount) * defPower / atkPower)
		return out
	}

	out := BattleOutcome{AttackerWon: false}
	if mode == domain.MarchRaid && !superior(defPower, atkPower, raidThresholdPerMille) {
		out.AttackerLosses = proportionalLosses(attackerCount, defPower, atkPower, raidFactorPerMille)
		out.DefenderLosses = proportionalLosses(defenderCount, atkPower, defPower, raidFactorPerMille)
		return out
	}
	out.AttackerLosses = attackerCount
	out.DefenderLosses = int(int64(defenderCount) * atkPower / defPower)
	return out
}

// ResolveBattle - детерминированный расчёт боя однотипных отрядов:
// (Атака x Количество) vs (Защита x Количество x Модификатор).
func ResolveBattle(attacker, defender int, mode domain.MarchType, p BattleParams) BattleOutcome {
	if attacker <= 0 {
		return BattleOutcome{}
	}
	if defender <= 0 {
		return BattleOutcome{AttackerWon: true}
	}
	atk := p.AttackStat * int64(attacker)
	def := p.DefenseStat * int64(defender) * p.DefenseModifierPerMille / 1000
	return ResolvePowerBattle(attacker, defender, atk, def, mode, p.RaidThresholdPerMille, p.RaidFactorPerMille)
}

// superior сообщает, что stronger превосходит weaker не слабее порога (промилле).
func superior(stronger, weaker, thresholdPerMille int64) bool {
	return stronger*1000 >= weaker*thresholdPerMille
}

// proportionalLosses - потери стороны при набеге без решающего перевеса:
// count * enemyPower * factor / (ownPower * 1000), не больше всего отряда.
func proportionalLosses(count int, enemyPower, ownPower, factorPerMille int64) int {
	losses := int(int64(count) * enemyPower * factorPerMille / (ownPower * 1000))
	if losses > count {
		losses = count
	}
	return losses
}
