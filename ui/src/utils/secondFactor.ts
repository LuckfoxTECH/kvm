export function secondFactorCredential(
  value: string,
): { code: string } | { recoveryCode: string } {
  const answer = value.trim();
  return /^\d{6}$/.test(answer) ? { code: answer } : { recoveryCode: answer };
}
