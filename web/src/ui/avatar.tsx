import "./avatar.css";

/** What an owner or a project looks like. picture is an address. */
export type AvatarLook = { gradient?: number; picture?: string };

export function Avatar({ gradient = 0, picture }: AvatarLook) {
  return picture ? (
    <img alt="" className="avatar" src={picture} />
  ) : (
    <span aria-hidden="true" className={"avatar project-gradient a" + gradient} />
  );
}
